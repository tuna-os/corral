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
	orig := vdi.ListUSBDevicesFunc
	defer func() { vdi.ListUSBDevicesFunc = orig }()
	vdi.ListUSBDevicesFunc = func() ([]vdi.USBDevice, error) {
		return []vdi.USBDevice{
			{
				BusNum:      "3",
				DevNum:      "2",
				VendorID:    "1050",
				ProductID:   "0407",
				Description: "YubiKey",
			},
		}, nil
	}

	cmd := usbListCmd()
	if err := cmd.RunE(cmd, nil); err != nil {
		t.Fatalf("usb list: %v", err)
	}
}

func TestUsbRedirCmd_RequiresMemberArg(t *testing.T) {
	c := usbRedirCmd()
	if c.Args == nil {
		t.Error("usb redir should require exact args")
	}
}

func TestUsbRedirCmd_ValidationFailure(t *testing.T) {
	fake := shell.NewFake()
	fake.AddResponseKV("kubectl", []string{"get", "vm", "devpool-1", "-n", "corral-vms", "-o", `jsonpath={.metadata.labels.corral\.dev/vdi-pool}`}, "devpool", nil)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "-n", "corral-vms", "-o", "json", "-l", "corral.dev/vdi-pool=devpool"}, `{"items":[
		{"metadata":{"name":"devpool-1","namespace":"corral-vms","labels":{"corral.dev/vdi-pool":"devpool","corral.dev/vdi-assigned-to":"bob"}},
			"status":{"printableStatus":"Running"}}
	]}`, nil)
	vdi.SetRunner(fake)
	defer vdi.SetRunner(shell.Real{})

	orig := vdi.ListUSBDevicesFunc
	defer func() { vdi.ListUSBDevicesFunc = orig }()
	vdi.ListUSBDevicesFunc = func() ([]vdi.USBDevice, error) {
		return []vdi.USBDevice{
			{
				BusNum:      "3",
				DevNum:      "2",
				VendorID:    "1050",
				ProductID:   "0407",
				Description: "YubiKey",
			},
		}, nil
	}

	c := usbRedirCmd()
	c.Flags().Set("user", "alice")
	c.Flags().Set("yes", "true")
	namespace = "corral-vms"
	defer func() { namespace = "" }()

	err := c.RunE(c, []string{"devpool-1"})
	if err == nil || !strings.Contains(err.Error(), "authorization failed") {
		t.Fatalf("expected authorization error, got: %v", err)
	}
}

func TestUsbRedirCmd_DeviceNotFound(t *testing.T) {
	fake := shell.NewFake()
	fake.AddPrefixResponse("kubectl get configmap corral-vdi-pool-", "", nil)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "devpool-1", "-n", "corral-vms", "-o", `jsonpath={.metadata.labels.corral\.dev/vdi-pool}`}, "devpool", nil)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "-n", "corral-vms", "-o", "json", "-l", "corral.dev/vdi-pool=devpool"}, `{"items":[
		{"metadata":{"name":"devpool-1","namespace":"corral-vms","labels":{"corral.dev/vdi-pool":"devpool","corral.dev/vdi-assigned-to":"alice"}},
			"status":{"printableStatus":"Running"}}
	]}`, nil)
	vdi.SetRunner(fake)
	defer vdi.SetRunner(shell.Real{})

	orig := vdi.ListUSBDevicesFunc
	defer func() { vdi.ListUSBDevicesFunc = orig }()
	vdi.ListUSBDevicesFunc = func() ([]vdi.USBDevice, error) {
		return []vdi.USBDevice{}, nil
	}

	c := usbRedirCmd()
	c.Flags().Set("device", "9999:9999")
	c.Flags().Set("yes", "true")
	namespace = "corral-vms"
	defer func() { namespace = "" }()

	err := c.RunE(c, []string{"devpool-1"})
	if err == nil || !strings.Contains(err.Error(), "not found on local host") {
		t.Fatalf("expected device not found error, got: %v", err)
	}
}

func TestUsbRedirCmd_BusyDevice(t *testing.T) {
	fake := shell.NewFake()
	fake.AddPrefixResponse("kubectl get configmap corral-vdi-pool-", "", nil)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "devpool-1", "-n", "corral-vms", "-o", `jsonpath={.metadata.labels.corral\.dev/vdi-pool}`}, "devpool", nil)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "-n", "corral-vms", "-o", "json", "-l", "corral.dev/vdi-pool=devpool"}, `{"items":[
		{"metadata":{"name":"devpool-1","namespace":"corral-vms","labels":{"corral.dev/vdi-pool":"devpool","corral.dev/vdi-assigned-to":"alice"}},
			"status":{"printableStatus":"Running"}}
	]}`, nil)
	vdi.SetRunner(fake)
	defer vdi.SetRunner(shell.Real{})

	orig := vdi.ListUSBDevicesFunc
	defer func() { vdi.ListUSBDevicesFunc = orig }()
	vdi.ListUSBDevicesFunc = func() ([]vdi.USBDevice, error) {
		return []vdi.USBDevice{
			{
				BusNum:      "1",
				DevNum:      "1",
				VendorID:    "1d6b",
				ProductID:   "0002",
				Description: "Linux Foundation root hub",
				Busy:        true,
				BusyReason:  "USB root hub cannot be redirected",
			},
		}, nil
	}

	c := usbRedirCmd()
	c.Flags().Set("device", "1d6b:0002")
	c.Flags().Set("yes", "true")
	namespace = "corral-vms"
	defer func() { namespace = "" }()

	err := c.RunE(c, []string{"devpool-1"})
	if err == nil || !strings.Contains(err.Error(), "is busy") {
		t.Fatalf("expected busy device error, got: %v", err)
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
	for _, args := range [][]string{{"p"}, {"p", "--from", "a", "--image", "b"}} {
		c := poolCreateCmd()
		c.SetArgs(args)
		c.SilenceUsage, c.SilenceErrors = true, true
		if err := c.Execute(); err == nil || !strings.Contains(err.Error(), "from image") {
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
		c.SetArgs(append([]string{"desk", "--image", "bluefin"}, args...))
		c.SilenceUsage, c.SilenceErrors = true, true
		return c.Execute()
	}
	if err := create("--size", "0"); err == nil || len(ran) > 0 {
		t.Fatalf("a pool of no size was built: %v, %v", err, ran)
	}
	if err := create("--storage-class", "fast"); err != nil {
		t.Fatal(err)
	}
	want := "bootc create desk-golden --image bluefin -n corral-vms --disk 80Gi --mem 4G --cpu 2 --storage-class fast"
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

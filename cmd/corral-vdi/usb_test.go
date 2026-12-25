package main

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/kubevirt"
	"github.com/tuna-os/corral/pkg/qemu"
	"github.com/tuna-os/corral/pkg/shell"
	"github.com/tuna-os/corral/pkg/vdi"
)

type redirCall struct {
	name string
	id   qemu.USBID
}

// redirFixture is a pool member of alice's on a fake cluster, with one stick
// plugged into this computer. It records what goes to the shared attach path.
func redirFixture(t *testing.T, assignee, status string, ports bool) (*shell.Fake, *[]redirCall) {
	t.Helper()
	fake := shell.NewFake()
	fake.AddPrefixResponse("kubectl get configmap corral-vdi-pool-", "", nil)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "devpool-1", "-n", "corral-vms", "-o", `jsonpath={.metadata.labels.corral\.dev/vdi-pool}`}, "devpool", nil)
	labels := `"corral.dev/vdi-pool":"devpool"`
	if assignee != "" {
		labels += `,"corral.dev/vdi-assigned-to":"` + assignee + `"`
	}
	fake.AddResponseKV("kubectl", []string{"get", "vm", "-n", "corral-vms", "-o", "json", "-l", "corral.dev/vdi-pool=devpool"},
		`{"items":[{"metadata":{"name":"devpool-1","namespace":"corral-vms","labels":{`+labels+`}},"status":{"printableStatus":"`+status+`"}}]}`, nil)
	spec := `{"domain":{"devices":{}}}`
	if ports {
		spec = `{"domain":{"devices":{"clientPassthrough":{}}}}`
	}
	fake.AddResponseKV("kubectl", []string{"get", "vm", "devpool-1", "-n", "corral-vms", "-o", "json"}, `{"spec":{"template":{"spec":`+spec+`}}}`, nil)
	fake.AddResponseKV("kubectl", []string{"get", "vmi", "devpool-1", "-n", "corral-vms", "--ignore-not-found", "-o", "json"}, `{"spec":`+spec+`,"status":{"phase":"Running"}}`, nil)
	vdi.SetRunner(fake)
	kubevirt.SetPackageRunner(fake)

	oldNamespace, oldContext, oldYes := namespace, contextName, assumeYes
	namespace, contextName = "corral-vms", ""
	oldDevices, oldAttach := usbDevices, attachUSB
	usbDevices = func() ([]qemu.USBDevice, error) {
		return []qemu.USBDevice{{USBID: qemu.USBID{Vendor: 0x1050, Product: 0x407, Name: "YubiKey"}, Port: "1-4"}}, nil
	}
	calls := &[]redirCall{}
	attachUSB = func(_ context.Context, _ io.Writer, name string, id qemu.USBID, dial func(context.Context) (net.Conn, error)) error {
		if dial == nil {
			t.Error("no way to the VM")
		}
		*calls = append(*calls, redirCall{name, id})
		return nil
	}
	t.Cleanup(func() {
		vdi.SetRunner(shell.Real{})
		kubevirt.SetPackageRunner(shell.Real{})
		namespace, contextName, assumeYes = oldNamespace, oldContext, oldYes
		usbDevices, attachUSB = oldDevices, oldAttach
	})
	return fake, calls
}

func runRedir(t *testing.T, flags ...string) error {
	t.Helper()
	c := usbRedirCmd()
	if err := c.ParseFlags(flags); err != nil {
		t.Fatal(err)
	}
	return c.RunE(c, []string{"devpool-1"})
}

func TestUSBRedir_UsesSharedAttach(t *testing.T) {
	for _, flags := range [][]string{{"--yes"}, {"--yes", "--device", "1050:0407", "--user", "alice"}} {
		_, calls := redirFixture(t, "alice", "Running", true)
		if err := runRedir(t, flags...); err != nil {
			t.Fatalf("%v: %v", flags, err)
		}
		if len(*calls) != 1 || (*calls)[0].name != "devpool-1" || (*calls)[0].id.String() != "1050:0407" {
			t.Errorf("%v: attached %+v", flags, *calls)
		}
	}
}

func TestUSBRedir_Refuses(t *testing.T) {
	for _, tc := range []struct {
		name, assignee, status string
		ports                  bool
		flags                  []string
		want                   string
	}{
		{"unassigned", "", "Running", true, []string{"--yes"}, "not assigned"},
		{"stopped", "alice", "Stopped", true, []string{"--yes"}, "stopped"},
		{"other user", "alice", "Running", true, []string{"--yes", "--user", "bob"}, "authorization failed"},
		{"no ports", "alice", "Running", false, []string{"--yes"}, "corral usb on devpool-1"},
		{"not plugged in", "alice", "Running", true, []string{"--yes", "--device", "dead:beef"}, "not found"},
		{"no confirmation", "alice", "Running", true, nil, "cancelled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, calls := redirFixture(t, tc.assignee, tc.status, tc.ports)
			assumeYes = false
			err := runRedir(t, tc.flags...)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
			if len(*calls) != 0 {
				t.Errorf("attached %+v", *calls)
			}
		})
	}
}

func TestUSBRedir_HonoursContext(t *testing.T) {
	fake, _ := redirFixture(t, "alice", "Running", true)
	t.Setenv("HOME", t.TempDir())
	contextName = "nowhere"
	if err := runRedir(t, "--yes"); err == nil || !strings.Contains(err.Error(), `unknown context "nowhere"`) {
		t.Errorf("err = %v", err)
	}
	if n := len(fake.Calls()); n != 0 {
		t.Errorf("%d commands ran", n)
	}
}

// A rule of the pool holds for a device of this computer too.
func TestUSBRedir_RuleOfThePool(t *testing.T) {
	fake, calls := redirFixture(t, "alice", "Running", true)
	settings := `{"metadata":{"name":"corral-vdi-pool-devpool","labels":{"corral.dev/vdi-pool":"devpool"}},"data":{"spec":"{\"version\":1,\"rules\":{\"usb\":\"off\"},\"source\":{\"from\":\"gold\",\"mode\":\"persistent\"}}"}}`
	fake.AddPrefixResponse("kubectl get configmap corral-vdi-pool-devpool", settings, nil)
	if err := runRedir(t, "--yes"); !errors.Is(err, vdi.ErrRuleOff) || !strings.Contains(err.Error(), "off: usb") {
		t.Errorf("err = %v, want ErrRuleOff", err)
	}
	if len(*calls) != 0 {
		t.Errorf("attached %+v", *calls)
	}
}

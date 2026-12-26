package cmd

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/tuna-os/corral/pkg/kubevirt"
	"github.com/tuna-os/corral/pkg/shell"
	"github.com/tuna-os/corral/pkg/types"
	"github.com/tuna-os/corral/pkg/vdi"
)

func TestListenLoopback_RefusesTheNetwork(t *testing.T) {
	if l, err := listenLoopback("0.0.0.0:0"); err == nil {
		_ = l.Close()
		t.Fatal("a port without a sign-in must not be open to the network")
	}
}

func TestDisplayPrinterHelpUsesBackendAddresses(t *testing.T) {
	localParts := strings.SplitN(displayPrintCmd.Long, "On a local VM,", 2)
	if len(localParts) != 2 {
		t.Fatal("help has no local-VM instructions")
	}
	if !strings.Contains(localParts[0], "Corral bootc desktop of a local VM adds this computer's default printer") {
		t.Error("help does not describe automatic bootc setup for a local VM")
	}
	kubevirtParts := strings.SplitN(localParts[1], "On KubeVirt,", 2)
	if len(kubevirtParts) != 2 {
		t.Fatal("help has no KubeVirt instructions")
	}
	if !strings.Contains(displayPrintCmd.Long, "A local Windows guest adds") ||
		!strings.Contains(displayPrintCmd.Long, "this computer's default printer by itself") ||
		!strings.Contains(displayPrintCmd.Long, "corral-printer.ps1 -Local") {
		t.Error("help does not describe automatic Windows setup for a local VM")
	}
	if !strings.Contains(kubevirtParts[0], "ipp://10.0.2.100:631/ipp/print") ||
		strings.Contains(kubevirtParts[0], "localhost:9843") {
		t.Errorf("local instructions use the wrong printer address: %s", kubevirtParts[0])
	}
	if !strings.Contains(kubevirtParts[1], "ipp://localhost:9843/ipp/print") {
		t.Errorf("KubeVirt instructions have no spice-webdavd address: %s", kubevirtParts[1])
	}
	if !strings.Contains(localParts[1], "Add-Printer -Name office -IppURL http://10.0.2.100:631/printers/office") {
		t.Error("help does not retain the manual by-address setup for a named queue")
	}
}

func TestForward(t *testing.T) {
	l, err := listenLoopback("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- forward(ctx, l, func() (net.Conn, error) {
			ours, theirs := net.Pipe()
			go func() { _, _ = io.Copy(theirs, theirs) }()
			return ours, nil
		})
	}()
	c, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, 5)
	if _, err := io.ReadFull(c, got); err != nil || string(got) != "hello" {
		t.Fatalf("got %q, %v", got, err)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("forward does not end")
	}
	// The open connection ends too.
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := c.Read(got); err == nil || strings.Contains(err.Error(), "timeout") {
		t.Fatalf("err = %v", err)
	}
}

// The commands do not turn on for a VM what its desktop pool turns off.
func TestRulesOfThePool(t *testing.T) {
	fake := shell.NewFake()
	kubevirt.SetDefaultRunner(fake)
	kubevirt.SetPackageRunner(fake)
	t.Cleanup(func() {
		kubevirt.SetDefaultRunner(nil)
		kubevirt.SetPackageRunner(shell.Real{})
	})
	fake.AddPrefixResponse("kubectl get vm --ignore-not-found desk-1 -n vdi", `{"metadata":{"name":"desk-1","labels":{"corral.dev/vdi-pool":"desk"}}}`, nil)
	vm := types.VM{Name: "desk-1", Namespace: "vdi", Backend: "kubevirt"}
	rules := func(json string) vdi.Rules {
		fake.AddPrefixResponse("kubectl get configmap corral-vdi-pool-desk", `{"metadata":{"labels":{"corral.dev/vdi-pool":"desk"}},"data":{"spec":"{\"version\":1,\"rules\":{`+json+`},\"source\":{\"mode\":\"persistent\"}}"}}`, nil)
		return poolRules(vm, kubevirt.InContext(""))
	}
	all := []string{kubevirt.AllowClipboard, kubevirt.AllowFiles, kubevirt.AllowFolder, kubevirt.AllowPrinter}
	if err := allowedByPool(rules(""), all); err != nil {
		t.Errorf("without rules: %v", err)
	}
	for i, rule := range []string{vdi.RuleClipboard, vdi.RuleFiles, vdi.RuleFolders, vdi.RulePrinters} {
		off := rules(`\"` + rule + `\":\"off\"`)
		for j, what := range all {
			if err := allowedByPool(off, []string{what}); errors.Is(err, vdi.ErrRuleOff) != (i == j) {
				t.Errorf("%s off: %s = %v", rule, what, err)
			}
		}
	}
	if err := rules(`\"usb\":\"off\"`).Err(vdi.RuleUSB); !errors.Is(err, vdi.ErrRuleOff) {
		t.Errorf("USB: %v", err)
	}
}

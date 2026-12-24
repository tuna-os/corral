package kubevirt

import (
	"io"
	"net"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tuna-os/corral/pkg/shell"
)

func TestUSBState(t *testing.T) {
	const on = `"spec":{"domain":{"devices":{"clientPassthrough":{}}}}`
	const off = `"spec":{"domain":{"devices":{}}}`
	for _, c := range []struct {
		name, vm, vmi string
		want          USBState
	}{
		{"off", off, "", USBState{}},
		{"waits for the start", on, "", USBState{Enabled: true}},
		{"waits for a restart", on, `{` + off + `,"status":{"phase":"Running"}}`, USBState{Enabled: true, Running: true}},
		{"starts", on, `{` + on + `,"status":{"phase":"Scheduling"}}`, USBState{Enabled: true}},
		{"ready", on, `{` + on + `,"status":{"phase":"Running"}}`, USBState{Enabled: true, Ready: true, Running: true}},
	} {
		t.Run(c.name, func(t *testing.T) {
			fake := shell.NewFake()
			fake.AddResponseKV("kubectl", []string{"get", "vm", "desk", "-n", "vms", "-o", "json"}, `{"spec":{"template":{`+c.vm+`}}}`, nil)
			fake.AddResponseKV("kubectl", []string{"get", "vmi", "desk", "-n", "vms", "--ignore-not-found", "-o", "json"}, c.vmi, nil)
			got, err := Kube{pkg: fake}.USB("vms", "desk")
			if err != nil || got != c.want {
				t.Errorf("got %+v, %v; want %+v", got, err, c.want)
			}
		})
	}
}

func TestSetUSB(t *testing.T) {
	for on, want := range map[bool]string{true: `"clientPassthrough":{}`, false: `"clientPassthrough":null`} {
		fake := shell.NewFake()
		fake.AddPrefixResponse("kubectl patch vm desk -n vms --type merge -p", "", nil)
		if err := (Kube{pkg: fake}).SetUSB("vms", "desk", on); err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(fake.Calls(), func(c shell.Call) bool { return strings.Contains(strings.Join(c.Args, " "), want) }) {
			t.Errorf("on=%v: %v", on, fake.Calls())
		}
	}
}

// fakeVirtctl runs a shell script in place of virtctl.
func fakeVirtctl(t *testing.T, script string) {
	t.Helper()
	old := consoleCommand
	t.Cleanup(func() { consoleCommand = old })
	consoleCommand = func(_ string, name string, args ...string) *exec.Cmd {
		if got := name + " " + strings.Join(args, " "); got != "virtctl usbredir desk -n vms --no-launch" {
			t.Errorf("command = %q", got)
		}
		return exec.Command("sh", "-c", script)
	}
}

func TestDialUSB(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	go func() {
		c, err := l.Accept()
		if err == nil {
			_, _ = c.Write([]byte("hi"))
			_ = c.Close()
		}
	}()
	fakeVirtctl(t, "echo User can connect usbredir client at: "+l.Addr().String()+" >&2; echo the port is in use >&2; exec sleep 60")
	conn, err := Kube{}.DialUSB("vms", "desk")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(conn); err != nil || string(got) != "hi" {
		t.Errorf("read %q, %v", got, err)
	}
	if err := conn.Close(); err != nil {
		t.Error(err)
	}
}

func TestDialUSB_SaysWhyItFailed(t *testing.T) {
	fakeVirtctl(t, "echo \"Can't access VMI desk: Not configured with USB Redirection\" >&2; exit 1")
	if _, err := (Kube{}).DialUSB("vms", "desk"); err == nil || !strings.Contains(err.Error(), "Not configured with USB") {
		t.Errorf("err = %v", err)
	}
	old := usbDialTimeout
	t.Cleanup(func() { usbDialTimeout = old })
	usbDialTimeout = 50 * time.Millisecond
	fakeVirtctl(t, "exec sleep 60")
	if _, err := (Kube{}).DialUSB("vms", "desk"); err == nil || !strings.Contains(err.Error(), "in time") {
		t.Errorf("err = %v", err)
	}
}

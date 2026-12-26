package kubevirt

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/tuna-os/corral/pkg/shell"
	"github.com/tuna-os/corral/pkg/vdagent"
)

// TestGuestAgentProcess is not a test: it is the program at the other end of
// kubectl exec, with a guest agent that takes one file and writes it to
// CORRAL_TEST_FILE.
func TestGuestAgentProcess(t *testing.T) {
	path := os.Getenv("CORRAL_TEST_FILE")
	if path == "" {
		t.Skip("only for TestSendFile")
	}
	send := func(kind uint32, body []byte) {
		var b []byte
		for _, v := range []uint32{1, uint32(20 + len(body)), 1, kind, 0, 0, uint32(len(body))} {
			b = binary.LittleEndian.AppendUint32(b, v)
		}
		if _, err := os.Stdout.Write(append(b, body...)); err != nil {
			os.Exit(1)
		}
	}
	send(6, make([]byte, 8))
	var message, file []byte
	for {
		var head [8]byte
		if _, err := io.ReadFull(os.Stdin, head[:]); err != nil {
			os.Exit(0)
		}
		part := make([]byte, binary.LittleEndian.Uint32(head[4:]))
		if _, err := io.ReadFull(os.Stdin, part); err != nil {
			os.Exit(1)
		}
		message = append(message, part...)
		if len(message) < 20 || len(message) < 20+int(binary.LittleEndian.Uint32(message[16:])) {
			continue
		}
		kind, body := binary.LittleEndian.Uint32(message[4:]), message[20:]
		message = nil
		switch kind {
		case 10:
			send(11, append(body[:4:4], 0, 0, 0, 0))
		case 12:
			file = append(file, body[12:]...)
			if strings.HasSuffix(string(file), "END") {
				if err := os.WriteFile(path, file, 0o600); err != nil {
					os.Exit(1)
				}
				send(11, append(body[:4:4], 3, 0, 0, 0))
			}
		}
	}
}

// aDisplay is a cluster with one VM, whose display allows a list of things.
func aDisplay(allows string) Kube {
	fake := shell.NewFake()
	fake.AddResponseKV("kubectl", []string{"get", "pods", "-n", "vms", "-l", "vm.kubevirt.io/name=desk",
		"--field-selector=status.phase=Running", "-o", displayTemplate}, "pod-a n1 hook-sidecar-0 "+allows+"\n", nil)
	return Kube{pkg: fake}
}

func TestSecondMonitor(t *testing.T) {
	old := consoleCommand
	t.Cleanup(func() { consoleCommand = old })
	var argv string
	consoleCommand = func(_ string, name string, args ...string) *exec.Cmd {
		argv = name + " " + strings.Join(args, " ")
		return exec.Command("true")
	}
	conn, err := aDisplay("files,monitor").DialSecondMonitor("vms", "desk")
	if err != nil {
		t.Fatal(err)
	}
	// Keys on the second monitor count against the idle time of a pool too.
	if _, ok := conn.(interface {
		SinceInput(context.Context) (time.Duration, error)
	}); !ok {
		t.Error("the display cannot be asked when it was last used")
	}
	_ = conn.Close()
	if want := "kubectl exec -i -n vms pod-a -c hook-sidecar-0 -- corral-display connect --socket /var/run/kubevirt-hooks/display/rdp2.sock"; argv != want {
		t.Errorf("argv = %q, want %q", argv, want)
	}
	argv = ""
	if _, err := aDisplay("files").DialSecondMonitor("vms", "desk"); !errors.Is(err, ErrMonitorOff) {
		t.Errorf("a VM without a second monitor: %v", err)
	}
	if _, err := (Kube{pkg: shell.NewFake()}).DialSecondMonitor("vms", "desk"); !errors.Is(err, ErrNoDisplay) {
		t.Errorf("a VM without the display: %v", err)
	}
	if argv != "" {
		t.Errorf("nothing may start in the container: %q", argv)
	}
}

func TestSendFile(t *testing.T) {
	old := consoleCommand
	t.Cleanup(func() { consoleCommand = old })
	path := t.TempDir() + "/got"
	var argv string
	consoleCommand = func(_ string, name string, args ...string) *exec.Cmd {
		argv = name + " " + strings.Join(args, " ")
		cmd := exec.Command(os.Args[0], "-test.run=^TestGuestAgentProcess$")
		cmd.Env = append(os.Environ(), "CORRAL_TEST_FILE="+path)
		return cmd
	}
	content := strings.Repeat("0123456789", 20000) + "END"
	k := aDisplay("clipboard,files")
	if err := k.SendFile(context.Background(), "vms", "desk", "a.txt", int64(len(content)), strings.NewReader(content)); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != content {
		t.Fatalf("the guest has %d bytes, %v", len(got), err)
	}
	if want := "kubectl exec -i -n vms pod-a -c hook-sidecar-0 -- corral-display connect --socket " + filesSocket; argv != want {
		t.Errorf("argv = %q, want %q", argv, want)
	}
}

func TestSendFile_Refuses(t *testing.T) {
	old, patience := consoleCommand, agentPatience
	t.Cleanup(func() { consoleCommand, agentPatience = old, patience })
	agentPatience = 100 * time.Millisecond
	script := ""
	consoleCommand = func(string, string, ...string) *exec.Cmd {
		if script == "" {
			t.Error("nothing may start in the container")
		}
		return exec.Command("sh", "-c", script)
	}
	for _, tc := range []struct {
		name, allows string
		size         int64
		want         error
	}{
		{"a VM where nobody allowed files", "clipboard", 1, ErrFilesOff},
		{"a file without end", "files", MaxGuestFile + 1, ErrFileTooLarge},
	} {
		if err := aDisplay(tc.allows).SendFile(context.Background(), "vms", "desk", "a", tc.size, strings.NewReader("x")); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
	script = "exec sleep 5"
	if err := aDisplay("files").SendFile(context.Background(), "vms", "desk", "a", 1, strings.NewReader("x")); !errors.Is(err, vdagent.ErrNoAgent) {
		t.Errorf("a guest without the agent: %v", err)
	}
	agentPatience = 5 * time.Second
	script = "echo forbidden >&2; exit 1"
	if err := aDisplay("files").SendFile(context.Background(), "vms", "desk", "a", 1, strings.NewReader("x")); err == nil || !strings.Contains(err.Error(), "forbidden") {
		t.Errorf("without the right to use exec: %v", err)
	}
}

// The apps offer a second monitor only where the running VM has one.
func TestListedSecondMonitor(t *testing.T) {
	fake := shell.NewFake()
	vmi := func(name, annotations string) string {
		return `{"metadata":{"name":"` + name + `","namespace":"vms","annotations":{` + annotations + `}}}`
	}
	const on = `"corral.dev/display":"hook-sidecar-0",`
	fake.AddResponse("kubectl get vmis -A -o json", `{"items":[`+strings.Join([]string{
		vmi("two", on+`"corral.dev/display-allows":"files,monitor"`),
		vmi("one", on+`"corral.dev/display-allows":"files"`),
		vmi("left", `"corral.dev/display-allows":"monitor"`), // no display
	}, ",")+`]}`, nil)
	idx := vmiStatusIndexWithRunner(fake)
	for name, want := range map[string]bool{"two": true, "one": false, "left": false} {
		if got := idx["vms/"+name].DisplayMonitor; got != want {
			t.Errorf("%s: %v, want %v", name, got, want)
		}
	}
}

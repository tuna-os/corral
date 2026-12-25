package kubevirt

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/tuna-os/corral/pkg/shell"
)

const theirSidecar = `{"image":"theirs","args":["--v"],"configMap":{"name":"c"}}`

func imagesOf(t *testing.T, sidecars []hookSidecar) string {
	t.Helper()
	b, err := json.Marshal(sidecars)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestWithDisplay(t *testing.T) {
	added, err := withDisplay("["+theirSidecar+"]", "", "ours:1")
	if err != nil {
		t.Fatal(err)
	}
	if len(added) != 2 || !strings.Contains(imagesOf(t, added), `"configMap":{"name":"c"}`) {
		t.Fatalf("the other sidecar must stay whole: %s", imagesOf(t, added))
	}
	if strings.Contains(imagesOf(t, added), "--allow") {
		t.Fatalf("nothing is allowed by itself: %s", imagesOf(t, added))
	}
	// A second "on" replaces the image and does not add another container.
	again, err := withDisplay(imagesOf(t, added), "hook-sidecar-1", "ours:2", AllowClipboard, AllowFiles)
	if err != nil || len(again) != 2 || strings.Contains(imagesOf(t, again), "ours:1") {
		t.Fatalf("again = %s, %v", imagesOf(t, again), err)
	}
	if !strings.Contains(imagesOf(t, again), `"args":["--allow=clipboard,files"]`) {
		t.Fatalf("the container must know what is allowed: %s", imagesOf(t, again))
	}
	off, err := withDisplay(imagesOf(t, again), "hook-sidecar-1", "")
	if err != nil || len(off) != 1 || strings.Contains(imagesOf(t, off), "ours") {
		t.Fatalf("off = %s, %v", imagesOf(t, off), err)
	}
	if _, err := withDisplay("{", "", "x"); err == nil {
		t.Fatal("a list that cannot be read must not be replaced")
	}
}

func TestSetDisplay_PatchesTheTemplate(t *testing.T) {
	fake := shell.NewFake()
	fake.AddResponseKV("kubectl", []string{"get", "vm", "desk", "-n", "vms", "-o", "json"},
		`{"metadata":{"resourceVersion":"7"},"spec":{"template":{"metadata":{"annotations":{}}}}}`, nil)
	k := Kube{pkg: patchRunner{fake, t}}
	if err := k.SetDisplay("vms", "desk", "ours:1"); err != nil {
		t.Fatal(err)
	}
}

// patchRunner checks the patch that SetDisplay sends.
type patchRunner struct {
	*shell.Fake
	t *testing.T
}

func (r patchRunner) Run(name string, args ...string) ([]byte, error) {
	if args[0] != "patch" {
		return r.Fake.Run(name, args...)
	}
	patch := args[len(args)-1]
	for _, want := range []string{
		`"resourceVersion":"7"`, `"corral.dev/display":"hook-sidecar-0"`, `\"image\":\"ours:1\"`,
	} {
		if !strings.Contains(patch, want) {
			r.t.Errorf("patch %s has no %s", patch, want)
		}
	}
	return nil, nil
}

func TestFindDisplay(t *testing.T) {
	args := []string{"get", "pods", "-n", "vms", "-l", "vm.kubevirt.io/name=desk",
		"--field-selector=status.phase=Running", "-o", displayTemplate}
	fake := shell.NewFake()
	fake.AddResponseKV("kubectl", args, "virt-launcher-desk-a n1  \nvirt-launcher-desk-c n1  files\nvirt-launcher-desk-b n1 hook-sidecar-0 clipboard,files\n", nil)
	d, ok := Kube{pkg: fake}.FindDisplay("vms", "desk")
	if !ok || d != (Display{Pod: "virt-launcher-desk-b", Container: "hook-sidecar-0", Allows: "clipboard,files"}) {
		t.Fatalf("d = %+v, %v", d, ok)
	}
	if _, ok := (Kube{pkg: fake}).FindDisplay("vms", "desk,a=b"); ok {
		t.Fatal("a name must not change the selector")
	}
}

// While a VM migrates, and just after, the pods of both nodes run. The VM is on
// the node that its VMI names.
func TestFindDisplay_Migration(t *testing.T) {
	args := []string{"get", "pods", "-n", "vms", "-l", "vm.kubevirt.io/name=desk",
		"--field-selector=status.phase=Running", "-o", displayTemplate}
	vmi := []string{"get", "vmi", "desk", "-n", "vms", "-o", "jsonpath={.status.nodeName}"}
	for node, want := range map[string]string{"n1": "pod-a", "n2": "pod-b"} {
		fake := shell.NewFake()
		fake.AddResponseKV("kubectl", args, "pod-a n1 hook-sidecar-0 \npod-b n2 hook-sidecar-0 \n", nil)
		fake.AddResponseKV("kubectl", vmi, node, nil)
		if d, ok := (Kube{pkg: fake}).FindDisplay("vms", "desk"); !ok || d.Pod != want {
			t.Errorf("VM on %s: d = %+v, %v, want %s", node, d, ok, want)
		}
	}
}

func TestDialRDP_UsesTheDisplay(t *testing.T) {
	old := consoleCommand
	t.Cleanup(func() { consoleCommand = old })
	var argv string
	consoleCommand = func(_ string, name string, args ...string) *exec.Cmd {
		argv = name + " " + strings.Join(args, " ")
		return exec.Command("cat")
	}
	conn, err := RealConsoleDialer{}.dialDisplay("vms", Display{Pod: "pod-a", Container: "hook-sidecar-0"})
	if err != nil {
		t.Fatal(err)
	}
	if want := "kubectl exec -i -n vms pod-a -c hook-sidecar-0 -- corral-display connect"; !strings.HasPrefix(argv, want) {
		t.Errorf("argv = %q, want %q", argv, want)
	}
	if _, err := conn.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, 5)
	if _, err := io.ReadFull(conn, got); err != nil || string(got) != "hello" {
		t.Fatalf("got %q, %v", got, err)
	}
	closed := make(chan struct{})
	go func() { _ = conn.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Close hangs")
	}
}

func TestDialFolder(t *testing.T) {
	old := consoleCommand
	t.Cleanup(func() { consoleCommand = old })
	args := []string{"get", "pods", "-n", "vms", "-l", "vm.kubevirt.io/name=desk",
		"--field-selector=status.phase=Running", "-o", displayTemplate}
	dial := func(allows, program string) (net.Conn, error) {
		consoleCommand = func(_ string, _ string, args ...string) *exec.Cmd {
			if all := strings.Join(args, " "); !strings.HasSuffix(all, "connect --socket "+shareSocket+" --exclusive") {
				t.Errorf("args = %q", all)
			}
			return exec.Command("sh", "-c", program)
		}
		fake := shell.NewFake()
		fake.AddResponseKV("kubectl", args, "pod-a n1 "+allows+"\n", nil)
		return Kube{pkg: fake}.DialFolder(context.Background(), "vms", "desk")
	}
	conn, err := dial("hook-sidecar-0 files,folder", "echo ready; cat")
	if err != nil {
		t.Fatal(err)
	}
	got := make([]byte, 5)
	if _, err := conn.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(conn, got); err != nil || string(got) != "hello" {
		t.Errorf("got %q, %v", got, err)
	}
	_ = conn.Close()
	for _, c := range []struct{ allows, program, want string }{
		{"", "echo ready", ErrNoDisplay.Error()},
		{"hook-sidecar-0 files", "echo ready", ErrFolderOff.Error()},
		{"hook-sidecar-0 folder", "echo somebody shares already >&2; exit 1", "somebody shares already"},
		{"hook-sidecar-0 folder", "echo something else", "too old"},
	} {
		if conn, err := dial(c.allows, c.program); err == nil || conn != nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q: conn = %v, err = %v, want %q", c.allows, conn, err, c.want)
		}
	}
	// A printer goes through the same port, and has a permission of its own.
	for allows, want := range map[string]error{"files,folder": ErrPrinterOff, "printer": nil} {
		consoleCommand = func(_ string, _ string, _ ...string) *exec.Cmd { return exec.Command("sh", "-c", "echo ready; cat") }
		fake := shell.NewFake()
		fake.AddResponseKV("kubectl", args, "pod-a n1 hook-sidecar-0 "+allows+"\n", nil)
		conn, err := Kube{pkg: fake}.DialPrinter(context.Background(), "vms", "desk")
		if !errors.Is(err, want) {
			t.Errorf("printer with %q: %v, want %v", allows, err, want)
		}
		if conn != nil {
			_ = conn.Close()
		}
	}
	if _, err := dial("hook-sidecar-0 printer", "echo ready"); !errors.Is(err, ErrFolderOff) {
		t.Errorf("a folder where only a printer is allowed: %v", err)
	}
	oldPatience := agentPatience
	t.Cleanup(func() { agentPatience = oldPatience })
	agentPatience = 100 * time.Millisecond
	if _, err := dial("hook-sidecar-0 folder", "exec sleep 60"); err == nil || !strings.Contains(err.Error(), "does not answer") {
		t.Errorf("err = %v", err)
	}
}

// A display that cannot say how long nobody used it is never idle.
func TestInputIdle(t *testing.T) {
	old := consoleCommand
	t.Cleanup(func() { consoleCommand = old })
	args := []string{"get", "pods", "-n", "vms", "-l", "vm.kubevirt.io/name=desk",
		"--field-selector=status.phase=Running", "-o", displayTemplate}
	for _, c := range []struct {
		name, pod, program string
		idle               time.Duration
		known              bool
	}{
		{"says so", "pod-a n1 hook-sidecar-0 ", "echo idle-v1 90500", 90500 * time.Millisecond, true},
		{"just used", "pod-a n1 hook-sidecar-0 ", "echo idle-v1 0", 0, true},
		{"older display", "pod-a n1 hook-sidecar-0 ", "echo the display server is not on idle.sock >&2; exit 1", 0, false},
		{"later answer", "pod-a n1 hook-sidecar-0 ", "echo idle-v2 90500", 0, false},
		{"cut off", "pod-a n1 hook-sidecar-0 ", "printf 'idle-v1 90'", 0, false},
		{"failed after it", "pod-a n1 hook-sidecar-0 ", "echo idle-v1 90500; exit 1", 0, false},
		{"negative", "pod-a n1 hook-sidecar-0 ", "echo idle-v1 -5", 0, false},
		{"too large", "pod-a n1 hook-sidecar-0 ", "echo idle-v1 9999999999999999", 0, false},
		{"silent", "pod-a n1 hook-sidecar-0 ", "exec sleep 60", 0, false},
		{"no display", "", "echo idle-v1 90500", 0, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.name == "silent" {
				patience := agentPatience
				t.Cleanup(func() { agentPatience = patience })
				agentPatience = 100 * time.Millisecond
			}
			consoleCommand = func(_ string, _ string, args ...string) *exec.Cmd {
				if all := strings.Join(args, " "); !strings.HasSuffix(all, "connect --socket "+idleSocket) {
					t.Errorf("args = %q", all)
				}
				return exec.Command("sh", "-c", c.program)
			}
			fake := shell.NewFake()
			fake.AddResponseKV("kubectl", args, c.pod+"\n", nil)
			idle, known := Kube{pkg: fake}.InputIdle(context.Background(), "vms", "desk")
			if idle != c.idle || known != c.known {
				t.Errorf("InputIdle = %v, %v, want %v, %v", idle, known, c.idle, c.known)
			}
		})
	}
}

func TestDialCommand_SaysWhyItEnded(t *testing.T) {
	conn, err := dialCommand(exec.Command("sh", "-c", "echo no such container >&2; exit 1"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.Read(make([]byte, 1)); err == nil || !strings.Contains(err.Error(), "no such container") {
		t.Fatalf("err = %v", err)
	}
}

// The program, the images and the command have one version.
func TestDisplayVersions(t *testing.T) {
	for path, want := range map[string]string{
		"../../display/Cargo.toml":                     "name = \"corral-display\"\nversion = \"" + displayVersion + "\"\n",
		"../../display/Containerfile":                  "FROM quay.io/kubevirt/sidecar-shim:" + displayKubeVirt + "@sha256:",
		"../../display/Containerfile.launcher":         "FROM quay.io/kubevirt/virt-launcher:" + displayKubeVirt + "@sha256:",
		"../../display/README.md":                      LauncherImage,
		"../../.github/workflows/kubevirt-display.yml": LauncherImage,
	} {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), want) {
			t.Errorf("%s does not have %q", path, want)
		}
	}
}

// clusterRunner answers like a cluster with a version and a launcher.
type clusterRunner struct {
	shell.Runner
	kubevirts, args string
}

func (c clusterRunner) Run(_ string, args ...string) ([]byte, error) {
	out := c.kubevirts
	if strings.Contains(strings.Join(args, " "), "virt-controller") {
		out = c.args
	}
	if out == "" {
		return nil, errors.New("forbidden")
	}
	return []byte(out), nil
}

func TestDisplayFitsTheCluster(t *testing.T) {
	const right = "kubevirt v1.8.2\n"
	launcher := func(image string) string { return `["--launcher-image","` + image + `","-v","2"]` }
	for name, c := range map[string]struct {
		kubevirts, args             string
		image, refused, cannotCheck bool
	}{
		"published":            {right, launcher(LauncherImage), true, false, false},
		"KubeVirt's own":       {right, launcher("quay.io/kubevirt/virt-launcher:v1.8.2"), true, true, false},
		"KubeVirt's by digest": {right, launcher("quay.io/kubevirt/virt-launcher@sha256:00"), true, true, false},
		"somebody's":           {right, launcher("registry:5000/virt-launcher:dbus"), true, false, false},
		"left after an update": {"kubevirt v1.9.0", launcher(LauncherImage), false, true, false},
		"no right to look":     {right, "", true, false, true},
		"no launcher named":    {right, `["-v","2"]`, true, false, true},
		"cut off":              {right, `["--launcher-image"]`, true, false, true},
		"no KubeVirt":          {"", "", false, false, true},
		"two of them":          {"a v1.8.2\nb v1.8.2\n", "", false, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			k := Kube{pkg: clusterRunner{shell.NewFake(), c.kubevirts, c.args}}
			image, err := k.PublishedDisplay()
			if (err == nil) != c.image || (err == nil && image != "ghcr.io/tuna-os/corral-display:v1.8.2-0.4.0") {
				t.Errorf("image = %q, %v", image, err)
			}
			unknown, err := k.CheckLauncher()
			if (err != nil) != c.refused || (unknown != nil) != c.cannotCheck {
				t.Errorf("launcher: unknown = %v, err = %v", unknown, err)
			}
		})
	}
}

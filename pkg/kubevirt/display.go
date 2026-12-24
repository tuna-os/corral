package kubevirt

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"

	"github.com/tuna-os/corral/pkg/logging"
)

// The integrated display of docs/rfc/0005: a container beside the VM takes
// the screen, sound and clipboard from QEMU over D-Bus and speaks RDP. It is
// a KubeVirt hook sidecar, and nothing in it listens on the network. Corral
// reaches it with `kubectl exec`, so the cluster's rights decide who may.

const (
	// displayAnnotation holds the name of the display's container. KubeVirt
	// copies it from the VM to the pod.
	displayAnnotation = "corral.dev/display"
	hooksAnnotation   = "hooks.kubevirt.io/hookSidecars"
	displaySocket     = "/var/run/kubevirt-hooks/display/rdp.sock"
)

// displayTemplate reads the running pods of a VM and their display container.
const displayTemplate = `jsonpath={range .items[*]}{.metadata.name}{" "}{.metadata.annotations.corral\.dev/display}{"\n"}{end}`

// Display is where the integrated display of a running VM is.
type Display struct{ Pod, Container string }

// FindDisplay returns the integrated display of a running VM. ok is false
// when the VM is off or started without one.
func (k Kube) FindDisplay(namespace, name string) (d Display, ok bool) {
	if name == "" || strings.ContainsAny(name, ",=! ") {
		return d, false // It would change the selector.
	}
	out, err := k.runPkg("kubectl", "get", "pods", "-n", namespace,
		"-l", "vm.kubevirt.io/name="+name, "--field-selector=status.phase=Running",
		"-o", displayTemplate)
	if err != nil {
		return d, false
	}
	for _, line := range strings.Split(string(out), "\n") {
		// Two pods run while a VM migrates. The later line is not certain to
		// be the newer one, and both show the same screen.
		if f := strings.Fields(line); len(f) == 2 {
			return Display{Pod: f[0], Container: f[1]}, true
		}
	}
	return d, false
}

// hookSidecar is the part of KubeVirt's hook sidecar that Corral reads. The
// other fields of somebody else's sidecar stay as they are.
type hookSidecar = map[string]json.RawMessage

// SetDisplay adds the integrated display to a VM, or takes it out when image
// is empty. It changes at the next start of the VM.
func (k Kube) SetDisplay(namespace, name, image string) error {
	out, err := k.runPkg("kubectl", "get", "vm", name, "-n", namespace, "-o", "json")
	if err != nil {
		return fmt.Errorf("reading VM %s/%s: %w", namespace, name, err)
	}
	var vm struct {
		Metadata struct {
			ResourceVersion string `json:"resourceVersion"`
		} `json:"metadata"`
		Spec struct {
			Template struct {
				Metadata struct {
					Annotations map[string]string `json:"annotations"`
				} `json:"metadata"`
			} `json:"template"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(out, &vm); err != nil {
		return fmt.Errorf("reading VM %s/%s: %w", namespace, name, err)
	}
	annotations := vm.Spec.Template.Metadata.Annotations
	sidecars, err := withDisplay(annotations[hooksAnnotation], annotations[displayAnnotation], image)
	if err != nil {
		return err
	}
	// null removes a key in a merge patch.
	patch := map[string]any{hooksAnnotation: nil, displayAnnotation: nil}
	if len(sidecars) > 0 {
		list, err := json.Marshal(sidecars)
		if err != nil {
			return err
		}
		patch[hooksAnnotation] = string(list)
	}
	if image != "" {
		patch[displayAnnotation] = sidecarName(len(sidecars) - 1)
	}
	body, err := json.Marshal(map[string]any{
		// The list is written whole, so somebody else's change must not be lost.
		"metadata": map[string]any{"resourceVersion": vm.Metadata.ResourceVersion},
		"spec":     map[string]any{"template": map[string]any{"metadata": map[string]any{"annotations": patch}}},
	})
	if err != nil {
		return err
	}
	if _, err := k.runPkg("kubectl", "patch", "vm", name, "-n", namespace, "--type", "merge", "-p", string(body)); err != nil {
		return fmt.Errorf("changing VM %s/%s: %w", namespace, name, err)
	}
	return nil
}

// sidecarName is the name that KubeVirt gives the container of a hook.
func sidecarName(index int) string { return fmt.Sprintf("hook-sidecar-%d", index) }

// withDisplay returns the hook sidecars of a VM without the display that
// Corral added before, and with a new one at the end when image is set.
func withDisplay(list, container, image string) ([]hookSidecar, error) {
	var sidecars, kept []hookSidecar
	if list != "" {
		if err := json.Unmarshal([]byte(list), &sidecars); err != nil {
			return nil, fmt.Errorf("the VM has hook sidecars that Corral cannot read: %w", err)
		}
	}
	for i, s := range sidecars {
		if container == "" || sidecarName(i) != container {
			kept = append(kept, s)
		}
	}
	if image == "" {
		return kept, nil
	}
	quoted, err := json.Marshal(image)
	if err != nil {
		return nil, err
	}
	return append(kept, hookSidecar{"image": quoted, "imagePullPolicy": json.RawMessage(`"IfNotPresent"`)}), nil
}

// dialDisplay joins the RDP socket in the display's container.
func (d RealConsoleDialer) dialDisplay(namespace string, display Display) (net.Conn, error) {
	return dialCommand(consoleCommand(d.Context, "kubectl", "exec", "-i", "-n", namespace, display.Pod,
		"-c", display.Container, "--", "corral-display", "connect", "--socket", displaySocket))
}

// commandConn is a connection to the standard input and output of a program.
type commandConn struct {
	net.Conn
	cmd  *exec.Cmd
	done chan struct{}
	why  atomic.Pointer[string]
}

func dialCommand(cmd *exec.Cmd) (net.Conn, error) {
	ours, theirs := net.Pipe()
	c := &commandConn{Conn: ours, cmd: cmd, done: make(chan struct{})}
	var stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = theirs, &stderr
	// Not cmd.Stdin: Wait would then wait for the next byte from us, also
	// after the program ended.
	stdin, err := cmd.StdinPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		return nil, errors.Join(err, ours.Close(), theirs.Close())
	}
	go func() {
		// Both ends when either side closes; Read reports why.
		if _, err := io.Copy(stdin, theirs); err != nil {
			slog.Debug("the display's program took no more", "error", err)
		}
		logging.Close(stdin)
	}()
	go func() {
		defer close(c.done)
		if err := cmd.Wait(); err != nil {
			why := strings.TrimSpace(stderr.String())
			if why == "" {
				why = err.Error()
			}
			c.why.Store(&why)
		}
		logging.Close(theirs)
	}()
	return c, nil
}

// Read says why the program ended, instead of only that it did.
func (c *commandConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if errors.Is(err, io.EOF) {
		if why := c.why.Load(); why != nil {
			return n, fmt.Errorf("the display closed the connection: %s", *why)
		}
	}
	return n, err
}

func (c *commandConn) Close() error {
	err := c.Conn.Close()
	if kill := c.cmd.Process.Kill(); kill != nil && !errors.Is(kill, os.ErrProcessDone) {
		err = errors.Join(err, kill)
	}
	<-c.done
	return err
}

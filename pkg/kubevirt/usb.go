package kubevirt

import (
	"bufio"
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
	"time"
)

// USB devices of a person's own computer, with KubeVirt's client passthrough.
// The VM has free USB ports, and each connection to its "usbredir"
// subresource plugs one device into one of them. The cluster's rights decide
// who may connect.

// USBState says whether a VM can take USB devices from a client.
type USBState struct {
	// Enabled is the setting of the VM. It changes what the next start does.
	Enabled bool `json:"enabled"`
	// Ready says that the VM runs and has the ports now.
	Ready bool `json:"ready"`
	// Running says that the VM runs, with or without the ports.
	Running bool `json:"running"`
}

type usbSpec struct {
	Domain struct {
		Devices struct {
			ClientPassthrough *struct{} `json:"clientPassthrough"`
		} `json:"devices"`
	} `json:"domain"`
}

func (s usbSpec) on() bool { return s.Domain.Devices.ClientPassthrough != nil }

// USB reads whether a VM can take USB devices.
func (k Kube) USB(namespace, name string) (USBState, error) {
	var state USBState
	out, err := k.runPkg("kubectl", "get", "vm", name, "-n", namespace, "-o", "json")
	if err != nil {
		return state, fmt.Errorf("reading VM %s/%s: %w", namespace, name, failed(err, out))
	}
	var vm struct {
		Spec struct {
			Template struct {
				Spec usbSpec `json:"spec"`
			} `json:"template"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(out, &vm); err != nil {
		return state, fmt.Errorf("reading VM %s/%s: %w", namespace, name, err)
	}
	state.Enabled = vm.Spec.Template.Spec.on()
	out, err = k.runPkg("kubectl", "get", "vmi", name, "-n", namespace, "--ignore-not-found", "-o", "json")
	if err != nil {
		return state, fmt.Errorf("reading the running VM %s/%s: %w", namespace, name, failed(err, out))
	}
	if strings.TrimSpace(string(out)) == "" {
		return state, nil // It is off.
	}
	var vmi struct {
		Spec   usbSpec `json:"spec"`
		Status struct {
			Phase string `json:"phase"`
		} `json:"status"`
	}
	if err := json.Unmarshal(out, &vmi); err != nil {
		return state, fmt.Errorf("reading the running VM %s/%s: %w", namespace, name, err)
	}
	state.Running = vmi.Status.Phase == "Running"
	state.Ready = state.Running && vmi.Spec.on()
	return state, nil
}

// SetUSB gives a VM ports for the USB devices of its clients, or takes them
// away. It changes at the next start of the VM.
func (k Kube) SetUSB(namespace, name string, on bool) error {
	value := "null"
	if on {
		value = "{}"
	}
	patch := `{"spec":{"template":{"spec":{"domain":{"devices":{"clientPassthrough":` + value + `}}}}}}`
	if out, err := k.runPkg("kubectl", "patch", "vm", name, "-n", namespace, "--type", "merge", "-p", patch); err != nil {
		return fmt.Errorf("changing VM %s/%s: %w", namespace, name, failed(err, out))
	}
	return nil
}

// usbDialTimeout bounds how long virtctl may take to reach the VM.
var usbDialTimeout = 30 * time.Second

// usbAddress is in the line that virtctl prints when it has the connection.
const usbAddress = "usbredir client at: "

// DialUSB connects to a free USB port of a running VM. The other end speaks
// the usbredir protocol.
//
// virtctl connects to the VM first, and then opens a port of this computer
// for one client. Without --no-launch it would start the program usbredirect,
// which not everybody has and which cannot work in a sandbox.
func (k Kube) DialUSB(namespace, name string) (net.Conn, error) {
	cmd := consoleCommand(k.context, "virtctl", "usbredir", name, "-n", namespace, "--no-launch")
	out, in, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	cmd.Stdout, cmd.Stderr = in, in
	if err := cmd.Start(); err != nil {
		return nil, errors.Join(err, in.Close(), out.Close())
	}
	c := &usbConn{cmd: cmd, done: make(chan struct{})}
	address := make(chan string, 1)
	go c.watch(out, address)
	err = in.Close()

	timeout := time.NewTimer(usbDialTimeout)
	defer timeout.Stop()
	if err == nil {
		select {
		case a := <-address:
			c.Conn, err = net.DialTimeout("tcp", a, 5*time.Second)
		case <-c.done:
			err = errors.New(c.reason("virtctl ended without a connection"))
		case <-timeout.C:
			err = errors.New("the VM's USB port did not answer in time")
		}
	}
	if err != nil {
		return nil, errors.Join(err, c.end())
	}
	return c, nil
}

// usbConn is a connection through virtctl, which ends with it.
type usbConn struct {
	net.Conn
	cmd  *exec.Cmd
	done chan struct{}
	last atomic.Pointer[string]
}

// watch reads what virtctl prints: the address first, and later why it ends.
func (c *usbConn) watch(out io.ReadCloser, address chan<- string) {
	defer close(c.done)
	const longest = 64 << 10
	lines := bufio.NewScanner(out)
	lines.Buffer(nil, longest)
	for lines.Scan() {
		line := strings.TrimSpace(lines.Text())
		if _, a, ok := strings.Cut(line, usbAddress); ok {
			select {
			case address <- a:
			default:
			}
		} else if line != "" {
			c.last.Store(&line)
		}
	}
	if err := errors.Join(lines.Err(), out.Close()); err != nil {
		slog.Debug("reading from virtctl", "error", err)
	}
	if err := c.cmd.Wait(); err != nil {
		slog.Debug("virtctl usbredir ended", "error", err)
	}
}

func (c *usbConn) reason(otherwise string) string {
	if last := c.last.Load(); last != nil {
		return *last
	}
	return otherwise
}

// Read says why virtctl ended, instead of only that it did.
func (c *usbConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if errors.Is(err, io.EOF) {
		select {
		case <-c.done:
			if last := c.last.Load(); last != nil {
				return n, fmt.Errorf("the USB connection ended: %s", *last)
			}
		case <-time.After(time.Second):
		}
	}
	return n, err
}

func (c *usbConn) end() error {
	err := c.cmd.Process.Kill()
	if errors.Is(err, os.ErrProcessDone) {
		err = nil
	}
	<-c.done
	return err
}

func (c *usbConn) Close() error { return errors.Join(c.Conn.Close(), c.end()) }

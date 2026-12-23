package talos

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// ConsoleCommand is the interactive serial console. talosctl puts its terminal
// into raw mode, so the caller must give it a real one.
func (c Client) ConsoleCommand(name string) (*exec.Cmd, error) {
	if err := validName(name); err != nil {
		return nil, err
	}
	return c.Command("hypervisor", "console", name)
}

// Logs prints the serial output the host kept; tail 0 means all of it.
func (c Client) Logs(name string, tail int) error {
	args, err := logArgs(name, tail)
	if err != nil {
		return err
	}
	return c.attached(args...)
}

func logArgs(name string, tail int) ([]string, error) {
	if err := validName(name); err != nil {
		return nil, err
	}
	args := []string{"logs", "--kind=vm", name}
	if tail > 0 {
		args = append(args, "--tail="+strconv.Itoa(tail))
	}
	return args, nil
}

// Screenshot saves the guest's display as a PNG at path.
func (c Client) Screenshot(name, path string) error {
	if err := validName(name); err != nil {
		return err
	}
	_, err := c.run("hypervisor", "screenshot", name, "--force", "--output="+path)
	return err
}

// vncReadyPattern matches the line talosctl prints once it listens. The guest
// is attached only when a viewer connects.
var vncReadyPattern = regexp.MustCompile(`VNC listener ready at TCP (\S+)`)

const vncReadyTimeout = 20 * time.Second

// vncTunnel is a running `talosctl hypervisor vnc`. It listens on a free
// loopback port and serves one viewer, so each console gets its own.
type vncTunnel struct {
	addr string
	cmd  *exec.Cmd
	done chan struct{} // closed when talosctl's output ends
	last string        // its last line; read only after done
}

// stop ends talosctl. An exit status is not an error here: the kill causes it.
func (t *vncTunnel) stop() error {
	if err := t.cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return fmt.Errorf("stopping talosctl hypervisor vnc: %w", err)
	}
	<-t.done
	var exit *exec.ExitError
	if err := t.cmd.Wait(); err != nil && !errors.As(err, &exit) {
		return fmt.Errorf("stopping talosctl hypervisor vnc: %w", err)
	}
	return nil
}

func (c Client) openVNC(name string) (*vncTunnel, error) {
	if err := validName(name); err != nil {
		return nil, err
	}
	cmd, err := c.Command("hypervisor", "vnc", name, "--port=0")
	if err != nil {
		return nil, err
	}
	return startVNC(cmd, vncReadyTimeout)
}

func startVNC(cmd *exec.Cmd, timeout time.Duration) (*vncTunnel, error) {
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("talosctl: %w", err)
	}
	t := &vncTunnel{cmd: cmd, done: make(chan struct{})}
	ready := make(chan string, 1)
	go func() {
		defer close(t.done)
		// Read to the end even after the address: a full pipe would block
		// talosctl.
		for lines := bufio.NewScanner(stderr); lines.Scan(); {
			t.last = lines.Text()
			if m := vncReadyPattern.FindStringSubmatch(t.last); m != nil {
				select {
				case ready <- m[1]:
				default:
				}
			}
		}
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case t.addr = <-ready:
		return t, nil
	case <-t.done:
		return nil, errors.Join(fmt.Errorf("talosctl hypervisor vnc: %s", strings.TrimSpace(t.last)), cmd.Wait())
	case <-timer.C:
		return nil, errors.Join(errors.New("talosctl hypervisor vnc: no listener in time"), t.stop())
	}
}

type vncConn struct {
	net.Conn
	tunnel *vncTunnel
}

func (v *vncConn) Close() error {
	return errors.Join(v.Conn.Close(), v.tunnel.stop())
}

// DialVNC opens the guest's display. Closing the stream also ends the talosctl
// process that carries it, so no listener outlives its viewer.
func (c Client) DialVNC(name string) (io.ReadWriteCloser, error) {
	tunnel, err := c.openVNC(name)
	if err != nil {
		return nil, err
	}
	conn, err := net.Dial("tcp", tunnel.addr)
	if err != nil {
		return nil, errors.Join(err, tunnel.stop())
	}
	return &vncConn{Conn: conn, tunnel: tunnel}, nil
}

// Viewer opens the guest's display for the person at this terminal: in
// remote-viewer when it is installed, else it prints the address for any VNC
// client and waits for Ctrl-C.
func (c Client) Viewer(name string) (err error) {
	tunnel, err := c.openVNC(name)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, tunnel.stop()) }()
	if viewer, err := exec.LookPath("remote-viewer"); err == nil {
		cmd := exec.Command(viewer, "vnc://"+tunnel.addr)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		return cmd.Run()
	}
	fmt.Printf("Console of %s: connect a VNC client to %s, and press Ctrl-C when done.\n", name, tunnel.addr)
	interrupt := make(chan os.Signal, 1)
	signal.Notify(interrupt, os.Interrupt)
	defer signal.Stop(interrupt)
	select {
	case <-interrupt:
		return nil
	case <-tunnel.done:
		return fmt.Errorf("talosctl hypervisor vnc ended: %s", strings.TrimSpace(tunnel.last))
	}
}

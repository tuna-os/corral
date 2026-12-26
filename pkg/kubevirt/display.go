package kubevirt

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/tuna-os/corral/pkg/logging"
	"github.com/tuna-os/corral/pkg/vdagent"
)

// The integrated display of docs/rfc/0005: a container beside the VM takes
// the screen, sound and clipboard from QEMU over D-Bus and speaks RDP. It is
// a KubeVirt hook sidecar, and nothing in it listens on the network. Corral
// reaches it with `kubectl exec`, so the cluster's rights decide who may.

const (
	// displayAnnotation holds the name of the display's container. KubeVirt
	// copies it from the VM to the pod.
	displayAnnotation = "corral.dev/display"
	// displayAllowsAnnotation lists what a viewer may do besides seeing and
	// typing: AllowClipboard, AllowFiles, AllowFolder, AllowPrinter and
	// AllowMonitor.
	displayAllowsAnnotation = "corral.dev/display-allows"
	// displayHeldAnnotation lists what somebody allowed for the VM and
	// LimitDisplay took away. It comes back when the limit goes.
	displayHeldAnnotation = "corral.dev/display-held-back"
	hooksAnnotation       = "hooks.kubevirt.io/hookSidecars"
	displaySocket         = "/var/run/kubevirt-hooks/display/rdp.sock"
	filesSocket           = "/var/run/kubevirt-hooks/display/files.sock"
	// secondSocket is the RDP of the second monitor. Not before display 0.5.0.
	secondSocket = "/var/run/kubevirt-hooks/display/rdp2.sock"
	// idleSocket says when a viewer last used the VM. Not in display 0.3.0.
	idleSocket = "/var/run/kubevirt-hooks/display/idle.sock"
	// shareSocket carries HTTP from the guest, for a folder or a printer.
	shareSocket = "/var/run/kubevirt-hooks/display/folder.sock"
)

// What SetDisplay can allow. Nothing of it is on by itself: more than one
// person can have the right to open a VM's console.
const (
	AllowClipboard = "clipboard"
	AllowFiles     = "files"
	AllowFolder    = "folder"
	AllowPrinter   = "printer"
	AllowMonitor   = "monitor" // a second one
)

// MaxGuestFile is the largest file that Corral sends into a guest.
const MaxGuestFile = 4 << 30

// agentPatience is how long SendFile waits for the guest agent to answer.
var agentPatience = 15 * time.Second

var (
	// ErrNoDisplay means that a VM runs without the integrated display.
	ErrNoDisplay = errors.New("the VM does not run with Corral's integrated display")
	// ErrFilesOff means that nobody allowed files for the VM.
	ErrFilesOff = errors.New("this VM does not take files: turn it on with `corral display on --files`")
	// ErrFolderOff means that nobody allowed a shared folder for the VM.
	ErrFolderOff = errors.New("this VM takes no shared folder: turn it on with `corral display on --folder`")
	// ErrPrinterOff means that nobody allowed a printer for the VM.
	ErrPrinterOff = errors.New("this VM takes no printer: turn it on with `corral display on --printer`")
	// ErrMonitorOff means that nobody turned a second monitor on for the VM.
	ErrMonitorOff = errors.New("this VM has no second monitor: turn it on with `corral display on --second-monitor` and restart it")
	// ErrFileTooLarge means that a file is larger than MaxGuestFile.
	ErrFileTooLarge = fmt.Errorf("the file is larger than %d GiB", MaxGuestFile>>30)
)

// displayTemplate reads the running pods of a VM and their display container.
const displayTemplate = `jsonpath={range .items[*]}{.metadata.name}{" "}{.spec.nodeName}{" "}{.metadata.annotations.corral\.dev/display}{" "}{.metadata.annotations.corral\.dev/display-allows}{"\n"}{end}`

// Display is where the integrated display of a running VM is.
type Display struct {
	Pod, Container string
	// Allows is the list of displayAllowsAnnotation.
	Allows string
}

// Allowed says whether the display lets a viewer do something, such as
// AllowFiles.
func (d Display) Allowed(what string) bool { return allows(d.Allows, what) }

func allows(list, what string) bool { return slices.Contains(strings.Split(list, ","), what) }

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
	var found []Display
	var nodes []string
	for _, line := range strings.Split(string(out), "\n") {
		// Without a display there are two words, or three spaces between the
		// node and the list.
		f := strings.Split(strings.TrimSpace(line), " ")
		if len(f) < 3 || f[2] == "" {
			continue
		}
		d = Display{Pod: f[0], Container: f[2]}
		if len(f) > 3 {
			d.Allows = f[3]
		}
		found, nodes = append(found, d), append(nodes, f[1])
	}
	if len(found) > 1 {
		// Two pods run while a VM migrates. Only the one on the VM's node
		// shows its screen.
		node, err := k.runPkg("kubectl", "get", "vmi", name, "-n", namespace, "-o", "jsonpath={.status.nodeName}")
		if i := slices.Index(nodes, string(node)); err == nil && i >= 0 {
			return found[i], true
		}
	}
	return d, len(found) > 0
}

// The images that Corral publishes for the display, with a tag of the version of
// KubeVirt and of display/Cargo.toml. Each runs only with that KubeVirt.
const (
	displayImage    = "ghcr.io/tuna-os/corral-display"
	launcherImage   = "ghcr.io/tuna-os/corral-virt-launcher"
	displayVersion  = "0.5.0"
	displayKubeVirt = "v1.8.2"
)

// LauncherImage is the virt-launcher with QEMU's D-Bus display.
const LauncherImage = launcherImage + ":" + displayKubeVirt + "-" + displayVersion

// PublishedDisplay returns the display image of Corral for the KubeVirt of the
// cluster.
func (k Kube) PublishedDisplay() (string, error) {
	version, _, err := k.installed()
	if err != nil {
		return "", fmt.Errorf("cannot read the version of KubeVirt, so use --image: %w", err)
	}
	if version != displayKubeVirt {
		return "", fmt.Errorf("the cluster has KubeVirt %s, and Corral publishes the display only for %s: build it for yours and use --image (display/README.md)", version, displayKubeVirt)
	}
	return displayImage + ":" + displayKubeVirt + "-" + displayVersion, nil
}

// CheckLauncher returns an error if the VMs of the cluster cannot start with the
// display. unknown says why Corral cannot tell, if it cannot.
func (k Kube) CheckLauncher() (unknown, err error) {
	version, namespace, err := k.installed()
	if err != nil {
		return err, nil
	}
	out, err := k.runPkg("kubectl", "get", "deployment", "virt-controller", "-n", namespace, "-o", "jsonpath={.spec.template.spec.containers[0].args}")
	if err != nil {
		return fmt.Errorf("reading virt-controller: %w", err), nil
	}
	var args []string
	if err := json.Unmarshal(out, &args); err != nil {
		return fmt.Errorf("reading virt-controller: %w", err), nil
	}
	i := slices.Index(args, "--launcher-image")
	if i < 0 || i+1 >= len(args) {
		return errors.New("virt-controller does not say which virt-launcher it uses"), nil
	}
	return nil, launcherFits(args[i+1], version)
}

func launcherFits(image, version string) error {
	if strings.HasPrefix(image, "quay.io/kubevirt/virt-launcher") {
		return errors.New("the cluster uses KubeVirt's own virt-launcher, which has no D-Bus display, so the VM would not start: set it to " + LauncherImage + " first (display/README.md)")
	}
	tag, ours := strings.CutPrefix(image, launcherImage+":")
	if ours && !strings.HasPrefix(tag, version+"-") {
		return fmt.Errorf("the cluster has KubeVirt %s, but its virt-launcher is %s, which is for another version", version, image)
	}
	return nil // Somebody's own image: they know what is in it.
}

// installed returns the version and the namespace of the KubeVirt that runs.
func (k Kube) installed() (version, namespace string, err error) {
	out, err := k.runPkg("kubectl", "get", "kubevirts.kubevirt.io", "-A", "-o", `jsonpath={range .items[*]}{.metadata.namespace}{" "}{.status.observedKubeVirtVersion}{"\n"}{end}`)
	if err != nil {
		return "", "", err
	}
	f := strings.Fields(string(out))
	if len(f) != 2 {
		return "", "", errors.New("the cluster does not say which KubeVirt it runs")
	}
	return f[1], f[0], nil
}

// hookSidecar is the part of KubeVirt's hook sidecar that Corral reads. The
// other fields of somebody else's sidecar stay as they are.
type hookSidecar = map[string]json.RawMessage

// SetDisplay adds the integrated display to a VM, or takes it out when image
// is empty. allow says what a viewer may do besides seeing and typing. It
// changes at the next start of the VM.
func (k Kube) SetDisplay(namespace, name, image string, allow ...string) error {
	version, annotations, err := k.templateAnnotations(namespace, name)
	if err != nil {
		return err
	}
	sidecars, err := withDisplay(annotations[hooksAnnotation], annotations[displayAnnotation], image, allow...)
	if err != nil {
		return err
	}
	// null removes a key in a merge patch.
	patch := map[string]any{hooksAnnotation: nil, displayAnnotation: nil, displayAllowsAnnotation: nil, displayHeldAnnotation: nil}
	if len(sidecars) > 0 {
		list, err := json.Marshal(sidecars)
		if err != nil {
			return err
		}
		patch[hooksAnnotation] = string(list)
	}
	if image != "" {
		patch[displayAnnotation] = sidecarName(len(sidecars) - 1)
		if len(allow) > 0 {
			patch[displayAllowsAnnotation] = strings.Join(allow, ",")
		}
	}
	return k.annotateTemplate(namespace, name, version, patch)
}

// templateAnnotations reads the annotations that the next start of a VM gets.
func (k Kube) templateAnnotations(namespace, name string) (version string, annotations map[string]string, err error) {
	out, err := k.runPkg("kubectl", "get", "vm", name, "-n", namespace, "-o", "json")
	if err != nil {
		return "", nil, fmt.Errorf("reading VM %s/%s: %w", namespace, name, err)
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
		return "", nil, fmt.Errorf("reading VM %s/%s: %w", namespace, name, err)
	}
	return vm.Metadata.ResourceVersion, vm.Spec.Template.Metadata.Annotations, nil
}

// annotateTemplate changes those annotations. null removes one.
func (k Kube) annotateTemplate(namespace, name, version string, annotations map[string]any) error {
	body, err := json.Marshal(map[string]any{
		// The list is written whole, so somebody else's change must not be lost.
		"metadata": map[string]any{"resourceVersion": version},
		"spec":     map[string]any{"template": map[string]any{"metadata": map[string]any{"annotations": annotations}}},
	})
	if err != nil {
		return err
	}
	if out, err := k.runPkg("kubectl", "patch", "vm", name, "-n", namespace, "--type", "merge", "-p", string(body)); err != nil {
		return fmt.Errorf("changing VM %s/%s: %w", namespace, name, commandError(out, err))
	}
	return nil
}

// sidecarName is the name that KubeVirt gives the container of a hook.
func sidecarName(index int) string { return fmt.Sprintf("hook-sidecar-%d", index) }

// withDisplay returns the hook sidecars of a VM without the display that
// Corral added before, and with a new one at the end when image is set.
func withDisplay(list, container, image string, allow ...string) ([]hookSidecar, error) {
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
	ours := hookSidecar{"image": quoted, "imagePullPolicy": json.RawMessage(`"IfNotPresent"`)}
	if len(allow) > 0 {
		// The container itself refuses the rest, whoever reaches it.
		args, err := json.Marshal([]string{"--allow=" + strings.Join(allow, ",")})
		if err != nil {
			return nil, err
		}
		ours["args"] = args
	}
	return append(kept, ours), nil
}

// DialSecondMonitor connects to the RDP server of the second monitor of a
// running VM.
func (k Kube) DialSecondMonitor(namespace, name string) (net.Conn, error) {
	display, err := k.secondMonitor(namespace, name)
	if err != nil {
		return nil, err
	}
	return RealConsoleDialer{Context: k.context}.dialScreen(namespace, display, secondSocket)
}

// CheckSecondMonitor says why a VM has no second monitor to connect to, or nil.
func (k Kube) CheckSecondMonitor(namespace, name string) error {
	_, err := k.secondMonitor(namespace, name)
	return err
}

func (k Kube) secondMonitor(namespace, name string) (Display, error) {
	display, ok := k.FindDisplay(namespace, name)
	if !ok {
		return display, ErrNoDisplay
	}
	if !display.Allowed(AllowMonitor) {
		return display, ErrMonitorOff
	}
	return display, nil
}

// dialDisplay joins the RDP socket in the display's container.
func (d RealConsoleDialer) dialDisplay(namespace string, display Display) (net.Conn, error) {
	return d.dialScreen(namespace, display, displaySocket)
}

// dialScreen joins the RDP socket of one monitor. Both count for the one time
// of the last input that the display says.
func (d RealConsoleDialer) dialScreen(namespace string, display Display, socket string) (net.Conn, error) {
	conn, err := d.dialSocket(namespace, display, socket)
	if err != nil {
		return nil, err
	}
	return &displayConn{Conn: conn, dial: func() (net.Conn, error) {
		return d.dialSocket(namespace, display, idleSocket)
	}}, nil
}

// displayConn is a console on the integrated display.
type displayConn struct {
	net.Conn
	dial func() (net.Conn, error) // to idleSocket of the same display
}

// SinceInput asks the display how long ago a viewer last used a key or the mouse.
// What passes through the connection is encrypted, so this is the only way to
// know. It is an error if the display does not say it, as one before 0.4.0.
func (c *displayConn) SinceInput(ctx context.Context) (time.Duration, error) {
	conn, err := c.dial()
	if err != nil {
		return 0, err
	}
	defer logging.Close(conn)
	defer context.AfterFunc(ctx, func() { logging.Close(conn) })()
	const enough = 64
	said, err := io.ReadAll(io.LimitReader(conn, enough))
	if ctx.Err() != nil {
		return 0, fmt.Errorf("the VM's display does not answer: %w", ctx.Err())
	}
	if err != nil {
		return 0, err
	}
	return readIdle(string(said))
}

var idleAnswer = regexp.MustCompile(`^idle ([0-9]{1,9})\n$`)

// readIdle reads the answer of the display: "idle", and whole seconds.
func readIdle(said string) (time.Duration, error) {
	m := idleAnswer.FindStringSubmatch(said)
	if m == nil {
		return 0, fmt.Errorf("the VM's display gave an answer that Corral does not know: %q", said)
	}
	seconds, err := strconv.Atoi(m[1])
	return time.Duration(seconds) * time.Second, err
}

func (d RealConsoleDialer) dialSocket(namespace string, display Display, socket string, more ...string) (net.Conn, error) {
	args := []string{"exec", "-i", "-n", namespace, display.Pod,
		"-c", display.Container, "--", "corral-display", "connect", "--socket", socket}
	return dialCommand(consoleCommand(d.Context, "kubectl", append(args, more...)...))
}

// SendFile puts a file into the guest of a VM with the integrated display. The
// display holds the port of the guest agent, and passes on only what is about
// files. The agent saves it in the Downloads folder of who is signed in.
func (k Kube) SendFile(ctx context.Context, namespace, name, file string, size int64, from io.Reader) error {
	if size > MaxGuestFile {
		return ErrFileTooLarge
	}
	display, ok := k.FindDisplay(namespace, name)
	if !ok {
		return ErrNoDisplay
	}
	if !display.Allowed(AllowFiles) {
		return ErrFilesOff
	}
	conn, err := RealConsoleDialer{Context: k.context}.dialSocket(namespace, display, filesSocket)
	if err != nil {
		return err
	}
	agent := vdagent.New(conn)
	defer agent.Close()
	// Starting the command in the container takes a moment too.
	first, cancel := context.WithTimeout(ctx, agentPatience)
	defer cancel()
	if err = agent.Wait(first); err == nil {
		err = agent.SendFile(ctx, file, size, from)
	}
	if err != nil && ctx.Err() != nil {
		return ctx.Err() // Not what broke when the connection went away.
	}
	if c, ok := conn.(*commandConn); ok && err != nil && !agent.Alive() {
		// Without the right to use exec, kubectl says so here.
		if why := c.why.Load(); why != nil {
			return errors.Join(err, errors.New(*why))
		}
	}
	return err
}

// ready is what `corral-display connect --exclusive` says first.
const ready = "ready\n"

// DialFolder connects to the port of a running VM that takes a shared folder.
// See package davshare. A VM takes one folder at a time.
func (k Kube) DialFolder(ctx context.Context, namespace, name string) (net.Conn, error) {
	return k.dialShare(ctx, namespace, name, AllowFolder, ErrFolderOff)
}

// DialPrinter connects to the same port for a printer. See package ippshare.
func (k Kube) DialPrinter(ctx context.Context, namespace, name string) (net.Conn, error) {
	return k.dialShare(ctx, namespace, name, AllowPrinter, ErrPrinterOff)
}

func (k Kube) dialShare(ctx context.Context, namespace, name, what string, off error) (net.Conn, error) {
	display, ok := k.FindDisplay(namespace, name)
	if !ok {
		return nil, ErrNoDisplay
	}
	if !display.Allowed(what) {
		return nil, off
	}
	conn, err := RealConsoleDialer{Context: k.context}.dialSocket(namespace, display, shareSocket, "--exclusive")
	if err != nil {
		return nil, err
	}
	if err := waitReady(ctx, conn); err != nil {
		return nil, err
	}
	return conn, nil
}

// waitReady reads the first word of the program at the other end, and closes
// conn if it says something else.
func waitReady(ctx context.Context, conn net.Conn) error {
	ctx, cancel := context.WithTimeout(ctx, agentPatience)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { logging.Close(conn) })
	word := make([]byte, len(ready))
	_, err := io.ReadFull(conn, word)
	if err == nil && string(word) != ready {
		err = errors.New("the VM's display is too old for shared folders and printers")
	}
	if !stop() {
		err = errors.New("the VM's display does not answer")
	}
	if err != nil {
		return errors.Join(err, conn.Close())
	}
	return nil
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

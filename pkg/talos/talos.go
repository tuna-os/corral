// Package talos manages the virtual machines of Talos Hypervisor hosts (Talos
// Linux 1.15 and later) through talosctl.
//
// A VM on Talos is a VirtualMachineConfig document in the machine
// configuration of one host. Reads go through `talosctl get`, power through
// `talosctl hypervisor`, and definition changes through `talosctl patch
// machineconfig`. Every patch uses the no-reboot mode, so nothing Corral does
// to a guest can reboot the host under it.
package talos

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/tuna-os/corral/pkg/config"
	"github.com/tuna-os/corral/pkg/shell"
)

// Namespace fills the namespace column and the {ns} segment of the web
// routes for Talos guests. Talos itself has no namespaces.
const Namespace = "talos"

var runner shell.Runner = shell.Real{}

// SetRunner replaces the command runner; tests pass a shell.Fake.
func SetRunner(r shell.Runner) { runner = r }

// Client talks to one hypervisor host.
type Client struct {
	// Node is the address of the host, the value of the Corral context.
	Node string
	// Options are the context's settings from config.yaml.
	Options config.TalosContextConfig

	ctx  context.Context // request context for command logs; nil outside a request
	next shell.Runner    // overrides the package runner; see WithRunner
}

// NewClient returns the client of the host at node, with the settings of the
// configured context for that address. It dials nothing.
func NewClient(node string) Client {
	c := Client{Node: node}
	def := config.DefaultContext()
	if node == "" && def.Backend == "talos" {
		c.Node = def.Context
	}
	for _, target := range config.Contexts() {
		if target.Backend != "talos" {
			continue
		}
		if c.Node == "" {
			c.Node = target.Context
		}
		if target.Context == c.Node {
			if target.Talos != nil {
				c.Options = *target.Talos
			}
			break
		}
	}
	return c
}

// WithContext returns c with its commands bound to ctx, so their log records
// carry the request ID that ctx carries.
func (c Client) WithContext(ctx context.Context) Client {
	c.ctx = ctx
	return c
}

// WithRunner returns c with its commands sent through r. The doctor and the
// setup scan use it, because each has its own runner.
func (c Client) WithRunner(r shell.Runner) Client {
	c.next = r
	return c
}

func (c Client) runner() shell.Runner {
	r := c.next
	if r == nil {
		r = runner
	}
	if c.ctx == nil {
		return r
	}
	return shell.Bind(c.ctx, r)
}

// nodePattern accepts one address or host name. talosctl reads a comma as a
// list of nodes, and one Corral context is one host.
var nodePattern = regexp.MustCompile(`^[A-Za-z0-9\[][A-Za-z0-9.:_%\[\]-]*$`)

// args puts the target flags after the talosctl command words.
func (c Client) args(command ...string) ([]string, error) {
	if c.Node == "" {
		return nil, errors.New("talos: no hypervisor host; add one with `corral context add NAME --backend talos --context NODE`")
	}
	if !nodePattern.MatchString(c.Node) {
		return nil, fmt.Errorf("talos: %q is not one node address", c.Node)
	}
	args := []string{"--nodes=" + c.Node}
	if c.Options.Talosconfig != "" {
		args = append(args, "--talosconfig="+c.Options.Talosconfig)
	}
	if c.Options.TalosContext != "" {
		args = append(args, "--context="+c.Options.TalosContext)
	}
	return append(command, args...), nil
}

func (c Client) run(command ...string) ([]byte, error) {
	args, err := c.args(command...)
	if err != nil {
		return nil, err
	}
	out, err := c.runner().Run("talosctl", args...)
	return out, commandError(out, err)
}

// commandError adds what talosctl printed to its exit status, which alone
// says nothing.
func commandError(out []byte, err error) error {
	if err == nil {
		return nil
	}
	if text := strings.TrimSpace(string(out)); text != "" {
		return fmt.Errorf("talosctl: %s: %w", text, err)
	}
	return fmt.Errorf("talosctl: %w", err)
}

// Command returns a talosctl process against the host for a caller that wires
// its streams itself, such as the web terminal.
func (c Client) Command(command ...string) (*exec.Cmd, error) {
	args, err := c.args(command...)
	if err != nil {
		return nil, err
	}
	return exec.Command("talosctl", args...), nil
}

func (c Client) attached(command ...string) error {
	cmd, err := c.Command(command...)
	if err != nil {
		return err
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

// namePattern is Talos's rule for a VM name, less a leading hyphen: talosctl
// would read that as a flag.
var namePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,62}$`)

func validName(name string) error {
	if !namePattern.MatchString(name) {
		return fmt.Errorf("talos: %q is not a VM name: use 1 to 63 letters, digits and hyphens, not starting with a hyphen", name)
	}
	return nil
}

// Start powers the guest on. Like Stop, the request holds until the host
// reboots, after which the document's own powerState applies again.
func (c Client) Start(name string) error { return c.power("start", name) }

// Stop asks the guest to shut down and returns at once. A guest that ignores
// ACPI keeps running.
func (c Client) Stop(name string) error { return c.power("stop", name) }

// Restart asks the guest to reboot.
func (c Client) Restart(name string) error { return c.power("reboot", name) }

func (c Client) power(verb, name string) error {
	if err := validName(name); err != nil {
		return err
	}
	_, err := c.run("hypervisor", verb, name)
	return err
}

// patch applies one document to the host's machine configuration. The
// document goes through stdin, because it can carry cloud-init credentials
// and a process's arguments are public on the machine.
func (c Client) patch(document any) error {
	doc, err := yaml.Marshal(document)
	if err != nil {
		return err
	}
	args, err := c.args("patch", "machineconfig", "--mode=no-reboot", "--patch=@/dev/stdin")
	if err != nil {
		return err
	}
	out, err := c.runner().RunStdin(string(doc), "talosctl", args...)
	return commandError(out, err)
}

// resource is one object of `talosctl get -o json`.
type resource[T any] struct {
	Metadata struct {
		ID string `json:"id"`
	} `json:"metadata"`
	Spec T `json:"spec"`
}

// get lists the resources of one type, by ID.
func get[T any](c Client, kind string) (map[string]T, error) {
	out, err := c.run("get", kind, "--output=json")
	if err != nil {
		return nil, err
	}
	found, err := decode[T](out)
	if err != nil {
		return nil, fmt.Errorf("talosctl get %s: %w", kind, err)
	}
	return found, nil
}

// decode reads talosctl's output: JSON objects one after another, not an
// array. The runner folds stderr in, so lines before an object are skipped.
func decode[T any](out []byte) (map[string]T, error) {
	found := map[string]T{}
	for {
		start := 0
		if !bytes.HasPrefix(out, []byte("{")) {
			start = bytes.Index(out, []byte("\n{"))
			if start < 0 {
				return found, nil
			}
			start++
		}
		out = out[start:]
		decoder := json.NewDecoder(bytes.NewReader(out))
		var object resource[T]
		if err := decoder.Decode(&object); err != nil {
			return nil, fmt.Errorf("unreadable output: %w", err)
		}
		found[object.Metadata.ID] = object.Spec
		out = out[decoder.InputOffset():]
	}
}

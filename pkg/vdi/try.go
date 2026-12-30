package vdi

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/tuna-os/corral/pkg/kubevirt"
)

// labelTry is on the VM that TryTemplate starts. Its value is the pool.
const labelTry = "corral.dev/vdi-try"

// ErrTemplateBad is a template whose desktop did not come up.
var ErrTemplateBad = errors.New("a desktop from the new template did not come up")

// trySettles is how long the guest agent has to go on answering, so that a guest that
// restarts again and again does not count as good. A var for the tests.
var trySettles = 30 * time.Second

func tryName(golden string) string { return golden + "-try" }

// TryTemplate makes one VM from golden that is in no pool, and starts it. It is good
// when its QEMU guest agent answers within limit. The VM goes away again in each case.
// Nobody's desktop changes here.
func TryTemplate(namespace, pool, golden string, limit time.Duration) (err error) {
	name := tryName(golden)
	if err := removeTry(namespace, golden, name); err != nil { // an earlier try can have stopped half way
		return err
	}
	defer func() {
		if goneErr := removeVM(namespace, name, true, poolCloneTimeout); goneErr != nil {
			err = errors.Join(err, fmt.Errorf("delete the VM %s of the try: %w", name, goneErr))
		}
	}()
	client := kubevirt.NewClient(namespace)
	if err := client.Clone(golden, name); err != nil {
		return fmt.Errorf("try %s: %w", golden, err)
	}
	if err := waitForVM(namespace, name, poolCloneTimeout); err != nil {
		return fmt.Errorf("try %s: %w", golden, err)
	}
	if _, err := run("kubectl", "label", "vm", name, "-n", namespace, labelTry+"="+pool, "--overwrite"); err != nil {
		return fmt.Errorf("try %s: %w", golden, err)
	}
	if err := client.StartVM(name); err != nil {
		return fmt.Errorf("try %s: start: %w", golden, err)
	}
	return waitForAgent(namespace, name, limit)
}

// removeTry deletes the VM that an earlier try left. A VM of somebody else that has
// the name stays, and is an error.
func removeTry(namespace, golden, name string) error {
	vm, found, err := getVM(namespace, name)
	if err != nil {
		return err
	}
	if found && vm.Metadata.Labels[labelTry] == "" {
		ours, err := cloneRuns(namespace, golden, name, true)
		if err != nil {
			return err
		}
		if !ours {
			return fmt.Errorf("the VM %s in ns/%s has the name that a try needs, and is not from one: rename or delete it", name, namespace)
		}
	}
	return removeVM(namespace, name, found, poolCloneTimeout)
}

// waitForAgent waits until the guest agent of the VM has answered for trySettles.
func waitForAgent(namespace, name string, limit time.Duration) error {
	deadline := time.Now().Add(limit)
	var since time.Time
	for {
		out, err := run("kubectl", "get", "vmi", name, "-n", namespace, "--ignore-not-found", "-o",
			`jsonpath={.status.phase}/{.status.conditions[?(@.type=="AgentConnected")].status}`)
		phase, agent, _ := strings.Cut(strings.TrimSpace(string(out)), "/")
		now := time.Now()
		switch {
		case err != nil: // says nothing about the guest
		case agent != "True":
			since = time.Time{}
		case since.IsZero():
			since = now
		}
		if !since.IsZero() && now.Sub(since) >= trySettles {
			return nil
		}
		if now.After(deadline) {
			switch {
			case err != nil:
				return fmt.Errorf("%w: its state could not be read: %w", ErrTemplateBad, err)
			case phase != "Running":
				return fmt.Errorf("%w: after %s the VM does not run (%s)", ErrTemplateBad, limit, either(phase, "it has no machine yet"))
			}
			return fmt.Errorf("%w: its guest agent did not answer in %s. The image must have qemu-guest-agent for this", ErrTemplateBad, limit)
		}
		time.Sleep(clonePollInterval)
	}
}

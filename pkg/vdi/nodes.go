package vdi

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/tuna-os/corral/pkg/logging"
)

// Work with programs that add and remove nodes (#956). Corral adds no node
// itself. It keeps two marks on the pod of each desktop, so that Cluster
// Autoscaler and Karpenter do not empty the node under a person, and it says
// when a desktop waits because it fits on no node.

// The marks that tell an autoscaler to leave the node of a pod alone.
const (
	annoSafeToEvict  = "cluster-autoscaler.kubernetes.io/safe-to-evict"
	annoDoNotDisrupt = "karpenter.sh/do-not-disrupt"
)

func nodeMarks() map[string]string {
	return map[string]string{annoSafeToEvict: "false", annoDoNotDisrupt: "true"}
}

// holdNode writes the marks into the template of a VM. KubeVirt copies the
// annotations there to the VM instance and to its pod at each start. A desktop
// that is off has no pod, so it holds no node.
//
// On a VM that runs, the change waits for the next start: KubeVirt compares only
// the spec of the template when it decides whether a VM needs a restart, and
// Corral compares nothing of the template. That is how the members of older
// releases get the marks.
//
// A failure is only logged. A desktop without the marks is better than none,
// and the next claim or start writes them again.
func holdNode(namespace, member string) {
	patch, err := json.Marshal(map[string]any{"spec": map[string]any{"template": map[string]any{"metadata": map[string]any{"annotations": nodeMarks()}}}})
	if err == nil {
		_, err = run("kubectl", "patch", "vm", member, "-n", namespace, "--type", "merge", "-p", string(patch))
	}
	if err != nil {
		slog.Warn("an autoscaler can empty the node of this desktop: writing the marks failed",
			"namespace", namespace, "desktop", member, "error", logging.Redact(err.Error()))
	}
}

// vmUnschedulable is KubeVirt's status of a VM whose pod fits on no node.
const vmUnschedulable = "ErrorUnschedulable"

type vmCondition struct {
	Type    string `json:"type"`
	Status  string `json:"status"`
	Reason  string `json:"reason"`
	Message string `json:"message"`
}

// unschedulable is what the scheduler says about the pod of a VM that fits on no
// node, or empty. KubeVirt copies the condition from the pod to the VM, and it
// stays there when the VM stops: so the status of the VM must agree.
func unschedulable(phase string, conditions []vmCondition) string {
	if phase != vmUnschedulable {
		return ""
	}
	for _, c := range conditions {
		if c.Type == "PodScheduled" && c.Status == "False" && c.Reason == "Unschedulable" {
			return c.Message
		}
	}
	return ""
}

// errWaiting is ErrNotRunning for a desktop that somebody started already.
var errWaiting error = waitingError{errors.New("the desktop is waiting for a machine; connect when it runs")}

type waitingError struct{ error }

func (waitingError) Is(target error) bool { return target == ErrNotRunning }

// notRunning says why nobody can connect to a desktop now.
func notRunning(ref MemberRef, state MemberState) error {
	if state.Unschedulable != "" {
		return fmt.Errorf("%w (%s)", errWaiting, ref.ID())
	}
	return fmt.Errorf("%w (%s is %s)", ErrNotRunning, ref.ID(), state.Phase)
}

// forActor adds what only an admin may read: the message of the scheduler names
// the nodes, their taints and what they have left.
func (d Desktop) forActor(a Actor) Desktop {
	if a.Admin {
		d.WaitReason = d.waitReason
	}
	d.Release = releaseFor(a, d.Mode)
	return d
}

// waits is what the scheduler says about a CT member that fits on no node.
func (m ctMemberObs) waits() string {
	if m.state() != CTMemberUnschedulable {
		return ""
	}
	return m.Unschedulable
}

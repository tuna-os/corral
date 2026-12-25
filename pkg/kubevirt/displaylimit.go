package kubevirt

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
)

// A limit from outside the VM on what its display allows, such as the rules of
// a desktop pool. The limit is written where the display itself reads it, so it
// holds for everybody who reaches the display, also without Corral.

// DisplaySwitches are the annotations of a VM's template about its display.
type DisplaySwitches struct {
	// Has says that the VM has the display at its next start.
	Has bool
	// Allows is what a viewer may do then. Held is what LimitDisplay took away.
	Allows, Held []string
}

// DisplaySwitchesOf reads them from the annotations of a template.
func DisplaySwitchesOf(annotations map[string]string) DisplaySwitches {
	return DisplaySwitches{
		Has:    annotations[displayAnnotation] != "",
		Allows: list(annotations[displayAllowsAnnotation]),
		Held:   list(annotations[displayHeldAnnotation]),
	}
}

// Limited returns the switches with off taken away, and with everything else
// that was held back given again.
func (d DisplaySwitches) Limited(off []string) DisplaySwitches {
	l := DisplaySwitches{Has: d.Has}
	for _, what := range append(slices.Clone(d.Allows), d.Held...) {
		switch {
		case slices.Contains(l.Allows, what) || slices.Contains(l.Held, what):
		case slices.Contains(off, what):
			l.Held = append(l.Held, what)
		default:
			l.Allows = append(l.Allows, what)
		}
	}
	slices.Sort(l.Allows)
	slices.Sort(l.Held)
	return l
}

// Equal reports whether both allow and hold back the same.
func (d DisplaySwitches) Equal(o DisplaySwitches) bool {
	return d.Has == o.Has && slices.Equal(d.Allows, o.Allows) && slices.Equal(d.Held, o.Held)
}

func list(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, ",")
}

// LimitDisplay takes off away from what the display of a VM allows, and gives
// back what an earlier limit took and this one does not. It never allows what
// nobody allowed for the VM. It changes at the next start of the VM. A VM
// without the display stays as it is.
func (k Kube) LimitDisplay(namespace, name string, off ...string) (changed bool, err error) {
	for range 5 { // KubeVirt writes to the VM too
		version, annotations, readErr := k.templateAnnotations(namespace, name)
		if readErr != nil {
			return false, readErr
		}
		now := DisplaySwitchesOf(annotations)
		if !now.Has {
			return false, nil
		}
		want := now.Limited(off)
		hooks, same, hookErr := limitHook(annotations[hooksAnnotation], annotations[displayAnnotation], want.Allows)
		if hookErr != nil {
			return false, fmt.Errorf("VM %s/%s: %w", namespace, name, hookErr)
		}
		if same && want.Equal(now) {
			return false, nil
		}
		patch := map[string]any{hooksAnnotation: hooks, displayAllowsAnnotation: nil, displayHeldAnnotation: nil}
		if len(want.Allows) > 0 {
			patch[displayAllowsAnnotation] = strings.Join(want.Allows, ",")
		}
		if len(want.Held) > 0 {
			patch[displayHeldAnnotation] = strings.Join(want.Held, ",")
		}
		if err = k.annotateTemplate(namespace, name, version, patch); err == nil {
			return true, nil
		}
		if !strings.Contains(err.Error(), "the object has been modified") {
			break
		}
	}
	return false, err
}

// limitHook writes allow into the arguments of the display's container. same is
// true when they are that already.
func limitHook(hooks, container string, allow []string) (_ string, same bool, err error) {
	var sidecars []hookSidecar
	if err := json.Unmarshal([]byte(hooks), &sidecars); err != nil {
		return "", false, fmt.Errorf("the VM has hook sidecars that Corral cannot read: %w", err)
	}
	for i, s := range sidecars {
		if sidecarName(i) != container {
			continue
		}
		var had, args []string
		if raw, ok := s["args"]; ok {
			if err := json.Unmarshal(raw, &had); err != nil {
				return "", false, fmt.Errorf("the arguments of the display: %w", err)
			}
		}
		for j := 0; j < len(had); j++ {
			if had[j] == "--allow" { // its value is the next one
				j++
			} else if !strings.HasPrefix(had[j], "--allow=") {
				args = append(args, had[j])
			}
		}
		if len(allow) > 0 {
			args = append(args, "--allow="+strings.Join(allow, ","))
		}
		if slices.Equal(had, args) {
			return hooks, true, nil
		}
		delete(s, "args")
		if len(args) > 0 {
			if s["args"], err = json.Marshal(args); err != nil {
				return "", false, err
			}
		}
		out, err := json.Marshal(sidecars)
		return string(out), false, err
	}
	return "", false, errors.New("the display of the VM is not among its hook sidecars")
}

// StartedDisplay says what the display allows of a VM that runs or starts. It
// is what the VM started with, not what the next start gets. started is false
// for a VM that is off.
func (k Kube) StartedDisplay(namespace, name string) (d DisplaySwitches, started bool, err error) {
	out, err := k.runPkg("kubectl", "get", "vmi", name, "-n", namespace, "--ignore-not-found", "-o", "json")
	if err != nil {
		return d, false, fmt.Errorf("reading the running VM %s/%s: %w", namespace, name, commandError(out, err))
	}
	if strings.TrimSpace(string(out)) == "" {
		return d, false, nil
	}
	var vmi struct {
		Metadata struct {
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal(out, &vmi); err != nil {
		return d, false, fmt.Errorf("reading the running VM %s/%s: %w", namespace, name, err)
	}
	return DisplaySwitchesOf(vmi.Metadata.Annotations), true, nil
}

// DialDisplay connects to the integrated display of a running VM, and to
// nothing else: ErrNoDisplay means that the VM has none. ConsoleDialer.Dial
// tries an RDP server in the guest then.
func (d RealConsoleDialer) DialDisplay(namespace, name string) (net.Conn, error) {
	display, ok := InContext(d.Context).FindDisplay(namespace, name)
	if !ok {
		return nil, ErrNoDisplay
	}
	return d.dialDisplay(namespace, display)
}

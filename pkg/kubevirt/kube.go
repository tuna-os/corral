package kubevirt

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/tuna-os/corral/pkg/shell"
)

// Kube is a context-bound set of package-level KubeVirt operations. Its zero
// value uses the package's current runners (the SetPackageRunner and
// SetApplyRunner test seams), so Kube{} is the default scope. InContext
// snapshots those runners and binds them to one kubeconfig context, so an
// operation keeps using that context even while other goroutines work on
// other clusters.
type Kube struct {
	context string
	pkg     shell.Runner
	apply   shell.Runner
}

// InContext returns a Kube whose commands target context. An empty context
// means the process's default cluster, and the returned Kube reads the
// package runners at call time, as the package-level wrappers always have.
func InContext(context string) Kube {
	if context == "" {
		return Kube{}
	}
	return Kube{
		context: context,
		pkg:     shell.WithKubeContext(getPackageRunner(), context),
		apply:   shell.WithKubeContext(getApplyRunner(), context),
	}
}

// KubeWith returns a Kube that runs its commands with runner.
func KubeWith(runner shell.Runner) Kube { return Kube{pkg: runner, apply: runner} }

// WithContext runs fn with a Kube bound to context. It does not change the
// package runners, so unrelated goroutines keep using the default context.
// Callers that need only one operation can call the Kube method directly.
func WithContext(context string, fn func(Kube) error) error {
	return fn(InContext(context))
}

// Runner runs commands in the cluster of k.
func (k Kube) Runner() shell.Runner { return k.packageRunner() }

func (k Kube) packageRunner() shell.Runner {
	if k.pkg != nil {
		return k.pkg
	}
	return getPackageRunner()
}

func (k Kube) applyRunner() shell.Runner {
	if k.apply != nil {
		return k.apply
	}
	return getApplyRunner()
}

// client returns a Client in the same scope. The default Kube keeps using
// NewClient so the SetDefaultRunner test seam keeps its existing meaning.
func (k Kube) client(ns string) *Client {
	c := NewClientForContext(ns, k.context)
	if k.pkg != nil {
		c.Runner = k.pkg
	}
	return c
}

// kube returns a Kube in the client's own context, keeping the client's
// explicit Runner as the command runner. SetApplyRunner remains the apply
// seam for the default context, matching the package-level helpers.
func (c *Client) kube() Kube {
	if c == nil {
		return Kube{}
	}
	k := InContext(c.Context)
	if c.Runner != nil {
		k.pkg = c.Runner
		k.apply = c.Runner
	}
	return k
}

func (k Kube) runPkg(name string, args ...string) ([]byte, error) {
	return k.packageRunner().Run(name, args...)
}

// bestEffort runs a cleanup-style command whose failure is deliberately
// tolerated (for example `delete --ignore-not-found`, or creating a namespace
// that may already exist).
func (k Kube) bestEffort(name string, args ...string) {
	if _, err := k.runPkg(name, args...); err != nil {
		return
	}
}

func (k Kube) runPkgStdin(stdin, name string, args ...string) ([]byte, error) {
	return k.packageRunner().RunStdin(stdin, name, args...)
}

// Apply marshals a manifest object and pipes it to kubectl apply.
func (k Kube) Apply(obj map[string]any) error {
	data, err := json.Marshal(obj)
	if err != nil {
		return err
	}
	return k.applyManifest(string(data))
}

// applyManifest pipes a YAML manifest string to kubectl apply.
func (k Kube) applyManifest(yaml string) error {
	out, err := k.applyRunner().RunStdin(yaml, "kubectl", "apply", "-f", "-")
	if err != nil {
		// RunStdin returns combined stdout+stderr; surface it so callers don't
		// just see "exit status 1".
		if msg := strings.TrimSpace(string(out)); msg != "" {
			return fmt.Errorf("%w: %s", err, msg)
		}
	}
	return err
}

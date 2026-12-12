package shell

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// standIn writes a program that prints its arguments, so a test can see the
// exact command line that Real started.
func standIn(t *testing.T, dir, name string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\ncat >/dev/null\necho \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// Real is the last step of every runner chain, and plugins and `corral
// import` use it with no wrapper. A kubectl or virtctl call that reaches it
// with no context must get the one Corral selected: without it the call runs
// in the kubeconfig's current context, which can be another cluster.
func TestReal_BindsTheSelectedKubeContext(t *testing.T) {
	dir := t.TempDir()
	kubectl := standIn(t, dir, "kubectl")
	virtctl := standIn(t, dir, "virtctl")
	rclone := standIn(t, dir, "rclone")
	t.Setenv("CORRAL_KUBE_CONTEXT", "lab")

	for _, tc := range []struct {
		name   string
		runner Runner
		bin    string
		args   []string
		want   string
	}{
		{"kubectl with no wrapper", Real{}, kubectl,
			[]string{"patch", "vm", "web-1", "-n", "default"},
			"--context=lab patch vm web-1 -n default"},
		{"virtctl with no wrapper", Real{}, virtctl,
			[]string{"image-upload", "dv", "web-1-disk"},
			"--context=lab image-upload dv web-1-disk"},
		{"virtctl through the kubectl timeout runner", WithKubectlTimeout(Real{}, "5s"), virtctl,
			[]string{"stop", "web-1", "-n", "default"},
			"--context=lab stop web-1 -n default"},
		{"a mutation through the kubectl timeout runner gets one context", WithKubectlTimeout(Real{}, "5s"), kubectl,
			[]string{"delete", "cronjob", "nightly", "-n", "default"},
			"--context=lab delete cronjob nightly -n default"},
		{"a bound runner keeps its own context", WithKubeContext(Real{}, "prod-b"), virtctl,
			[]string{"stop", "web-1"},
			"--context=prod-b stop web-1"},
		{"a context in the call is kept", Real{}, kubectl,
			[]string{"--context", "other", "get", "pods"},
			"--context other get pods"},
		{"another program is not touched", Real{}, rclone,
			[]string{"copyto", "remote:disk", "disk"},
			"copyto remote:disk disk"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := tc.runner.Run(tc.bin, tc.args...)
			if got := strings.TrimSpace(string(out)); err != nil || got != tc.want {
				t.Errorf("Run started %q (%v), want %q", got, err, tc.want)
			}
			out, err = tc.runner.RunStdin("manifest", tc.bin, tc.args...)
			if got := strings.TrimSpace(string(out)); err != nil || got != tc.want {
				t.Errorf("RunStdin started %q (%v), want %q", got, err, tc.want)
			}
		})
	}

	// No selected context: the call is left alone, as before.
	t.Setenv("CORRAL_KUBE_CONTEXT", "")
	out, err := Real{}.Run(virtctl, "stop", "web-1")
	if got := strings.TrimSpace(string(out)); err != nil || got != "stop web-1" {
		t.Errorf("with no selected context Run started %q (%v), want %q", got, err, "stop web-1")
	}
}

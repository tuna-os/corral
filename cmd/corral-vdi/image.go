package main

import (
	"fmt"
	"os"
	"os/exec"

	"github.com/tuna-os/corral/pkg/kubevirt"
)

// goldenImage is a pool's template built from a bootc image. Its disk never
// runs before the clones are made, so each member makes its own machine ID,
// SSH host keys and agent identity at its first start.
type goldenImage struct {
	image, disk, mem, storageClass, sshKey string
	cpu                                    int
}

// corralRun runs the core CLI, which finds the bootc plugin. Tests replace it.
var corralRun = func(args ...string) error {
	bin, err := exec.LookPath("corral")
	if err != nil {
		return fmt.Errorf("--image needs the corral command: %w", err)
	}
	cmd := exec.Command(bin, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stderr, os.Stderr
	return cmd.Run()
}

func goldenName(pool string) string { return pool + "-golden" }

// nextGoldenName is the first free <pool>-golden-<n>, for a pool update. The
// old template stays: claims and failed recycles can still name it.
func nextGoldenName(pool, ns string) string {
	for n := 2; ; n++ {
		if name := fmt.Sprintf("%s-%d", goldenName(pool), n); !kubevirt.NewClient(ns).VMExists(name) {
			return name
		}
	}
}

// build makes the golden VM called name and leaves it off.
func (g goldenImage) build(name, ns string) (string, error) {
	if kubevirt.NewClient(ns).VMExists(name) {
		return "", fmt.Errorf("VM %q exists already in ns/%s: use --from %s if it never ran, or delete it", name, ns, name)
	}
	args := []string{"bootc", "create", name, "--image", g.image, "-n", ns, "--disk", g.disk, "--mem", g.mem, "--cpu", fmt.Sprint(g.cpu)}
	for flag, value := range map[string]string{"--storage-class": g.storageClass, "--ssh-key": g.sshKey, "--context": contextName} {
		if value != "" {
			args = append(args, flag, value)
		}
	}
	if err := corralRun(args...); err != nil {
		return "", fmt.Errorf("building %s from %s: %w", name, g.image, err)
	}
	return name, nil
}

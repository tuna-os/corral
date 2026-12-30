package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"time"

	"github.com/spf13/cobra"
	"github.com/tuna-os/corral/pkg/vdi"
)

// goldenImage is a pool's template built from a bootc image. Its disk never
// runs before the clones are made, so each member makes its own machine ID,
// SSH host keys and agent identity at its first start.
type goldenImage struct {
	image, disk, mem, storageClass, sshKey string
	cpu                                    int
	homeDisk                               bool // the pool has home disks
	accounts                               bool // its desktops sign their person in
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

// addFlags adds the flags that say how to build. The defaults differ between
// a new pool and an update, which keeps what the pool has.
func (g *goldenImage) addFlags(c *cobra.Command, disk, mem string, cpu int, note string) {
	c.Flags().StringVar(&g.image, "image", "", "Bootc image to build the pool template from: a catalog name or an OCI ref")
	c.Flags().StringVar(&g.disk, "disk", disk, "With --image: disk size"+note)
	c.Flags().StringVar(&g.mem, "mem", mem, "With --image: memory"+note)
	c.Flags().IntVar(&g.cpu, "cpu", cpu, "With --image: vCPUs"+note)
	c.Flags().StringVar(&g.storageClass, "storage-class", "", "With --image: StorageClass for the disk (default: "+either(note == "", "cluster preference", "as now")+")")
	c.Flags().StringVar(&g.sshKey, "ssh-key", "", "With --image: SSH public key (default: "+either(note == "", "~/.ssh/*.pub", "as now")+")")
}

func either(first bool, a, b string) string {
	if first {
		return a
	}
	return b
}

// build makes the golden VM and leaves it off.
func (g goldenImage) build(name, ns string) error {
	taken, err := vdi.VMNames(ns)
	if err != nil {
		return err
	}
	if taken[name] {
		return fmt.Errorf("VM %q exists already in ns/%s: use --from %s if it never ran, or delete it", name, ns, name)
	}
	args := []string{"bootc", "create", name, "--image", g.image, "-n", ns, "--disk", g.disk, "--mem", g.mem, "--cpu", fmt.Sprint(g.cpu)}
	for _, flag := range [][2]string{{"--storage-class", g.storageClass}, {"--ssh-key", g.sshKey}, {"--context", contextName}} {
		if flag[1] != "" {
			args = append(args, flag[0], flag[1])
		}
	}
	if g.homeDisk {
		args = append(args, "--home-disk")
	}
	if g.accounts {
		args = append(args, "--session-disk")
	}
	if err := corralRun(args...); err != nil {
		return fmt.Errorf("building %s from %s: %w", name, g.image, err)
	}
	return nil
}

func poolUpdateCmd() *cobra.Command {
	var from string
	var try time.Duration
	var golden goldenImage
	c := &cobra.Command{
		Use:   "update <name>",
		Short: "Give an ephemeral pool a new image",
		Long: `Give an ephemeral pool a new image.

--image builds a new template VM beside the one in use. When the build fails,
the pool stays as it is. --from takes a VM that you made.

With --try 10m, Corral first starts one VM from the new template that nobody can
get. If its QEMU guest agent does not answer in that time, the pool stays as it is.
The VM is deleted then in each case. This finds an image that does not start. It
does not find one whose desktop session is broken. The image needs qemu-guest-agent,
and the cluster needs room for one more desktop.

Then each free desktop is made again, one after the other. A desktop that
somebody uses changes when the person leaves. If this stops half way, run it
again with --from and the name of the new template.

Corral does not delete the old template. A persistent pool cannot be updated:
its desktops keep their disks. Home disks stay as they are. A pool with accounts
keeps them: a VM for --from must be built with corral bootc create --session-disk.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			pool, ns, out := args[0], nsOrDefault(), cmd.OutOrStdout()
			if cmd.Flags().Changed("try") && try < time.Minute {
				return errors.New("--try must be a minute or more, for example 10m")
			}
			var sayErr error
			done, err := vdi.GiveImage(ns, pool, vdi.NewImage{
				Image: golden.image, From: from, Try: try,
				Size: vdi.VMSize{CPU: golden.cpu, Mem: golden.mem, Disk: golden.disk, StorageClass: golden.storageClass, SSHKey: golden.sshKey},
				Build: func(t vdi.TemplateBuild) error {
					g := goldenImage{image: t.Image, disk: t.Size.Disk, mem: t.Size.Mem, cpu: t.Size.CPU, storageClass: t.Size.StorageClass, sshKey: t.Size.SSHKey, homeDisk: t.Home, accounts: t.Accounts}
					return g.build(t.Name, t.Namespace)
				},
				Say: func(step, template string) {
					if step == vdi.StepTry {
						_, sayErr = fmt.Fprintf(out, "trying %s in a VM of its own, for %s at most\n", template, try)
					}
				},
			})
			err = errors.Join(err, sayErr)
			for _, line := range []struct {
				what  string
				names []string
			}{{"made again", done.Renewed}, {"has it already", done.Current}, {"in use, changes when its claim ends", done.Later}} {
				for _, name := range line.names {
					if _, werr := fmt.Fprintf(out, "  %-24s %s\n", name, line.what); werr != nil {
						return werr
					}
				}
			}
			if err != nil {
				return err
			}
			if _, err := fmt.Fprintf(out, "pool %q now uses %s\n", pool, done.New); err != nil {
				return err
			}
			if done.Old != "" && done.Old != done.New {
				_, err = fmt.Fprintf(out, "the old template %s stays; delete it when you do not want to go back\n", done.Old)
			}
			return err
		},
	}
	c.Flags().StringVar(&from, "from", "", "Existing VM to use as the new template")
	c.Flags().DurationVar(&try, "try", 0, "First start one VM from the new template, and wait this long for its guest agent, for example 10m")
	golden.addFlags(c, "", "", 0, " (default: as now)")
	c.MarkFlagsOneRequired("from", "image")
	c.MarkFlagsMutuallyExclusive("from", "image")
	return c
}

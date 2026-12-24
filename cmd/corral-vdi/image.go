package main

import (
	"fmt"
	"os"
	"os/exec"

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

func goldenName(pool string) string { return pool + "-golden" }

// nextGoldenName is a free name for a new template of pool: the build must not
// touch the one in use.
func nextGoldenName(pool, current string, taken map[string]bool) string {
	name := goldenName(pool)
	for i := 2; taken[name] || name == current; i++ {
		name = fmt.Sprintf("%s-%d", goldenName(pool), i)
	}
	return name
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

// inherit fills what the flags left open from the template in use.
func (g *goldenImage) inherit(size vdi.VMSize) {
	fill := func(have *string, from, last string) {
		if *have == "" {
			*have = from
		}
		if *have == "" {
			*have = last
		}
	}
	fill(&g.disk, size.Disk, "80Gi")
	fill(&g.mem, size.Mem, "4G")
	fill(&g.storageClass, size.StorageClass, "")
	fill(&g.sshKey, size.SSHKey, "")
	if g.cpu == 0 {
		g.cpu = max(size.CPU, 0)
	}
	if g.cpu == 0 {
		g.cpu = 2
	}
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
	var golden goldenImage
	c := &cobra.Command{
		Use:   "update <name>",
		Short: "Give an ephemeral pool a new image",
		Long: `Give an ephemeral pool a new image.

--image builds a new template VM beside the one in use. When the build fails,
the pool stays as it is. --from takes a VM that you made.

Then each free desktop is made again, one after the other. A desktop that
somebody uses changes when the person leaves. If this stops half way, run it
again with --from and the name of the new template.

Corral does not delete the old template. A persistent pool cannot be updated:
its desktops keep their disks. Home disks stay as they are. A pool with accounts
keeps them: a VM for --from must be built with corral bootc create --session-disk.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			pool, ns, out := args[0], nsOrDefault(), cmd.OutOrStdout()
			template, err := vdi.TemplateOf(ns, pool)
			if err != nil {
				return err
			}
			if !template.Ephemeral { // before a build that takes minutes
				return fmt.Errorf("pool %q: %w", pool, vdi.ErrPersistentPool)
			}
			if golden.image != "" {
				taken, err := vdi.VMNames(ns)
				if err != nil {
					return err
				}
				size, err := vdi.SizeOf(ns, template.Golden)
				if err != nil {
					return err
				}
				golden.inherit(size)
				golden.homeDisk, golden.accounts = template.Home, template.Accounts
				from = nextGoldenName(pool, template.Golden, taken)
				if err := golden.build(from, ns); err != nil {
					return fmt.Errorf("%w (pool %q did not change)", err, pool)
				}
			}
			done, err := vdi.UpdatePool(ns, pool, from)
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
				return fmt.Errorf("%w\nto go on: corral vdi pool update %s --from %s", err, pool, from)
			}
			if _, err := fmt.Fprintf(out, "pool %q now uses %s\n", pool, from); err != nil {
				return err
			}
			if template.Golden != "" && template.Golden != from {
				_, err = fmt.Fprintf(out, "the old template %s stays; delete it when you do not want to go back\n", template.Golden)
			}
			return err
		},
	}
	c.Flags().StringVar(&from, "from", "", "Existing VM to use as the new template")
	golden.addFlags(c, "", "", 0, " (default: as now)")
	c.MarkFlagsOneRequired("from", "image")
	c.MarkFlagsMutuallyExclusive("from", "image")
	return c
}

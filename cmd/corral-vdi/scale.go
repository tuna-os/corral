package main

import (
	"fmt"

	"github.com/spf13/cobra"
	"github.com/tuna-os/corral/pkg/config"
	"github.com/tuna-os/corral/pkg/registry"
	"github.com/tuna-os/corral/pkg/types"
	"github.com/tuna-os/corral/pkg/vdi"
)

func poolScaleCmd() *cobra.Command {
	var opts vdi.ScaleOpts
	c := &cobra.Command{
		Use:   "scale <name>",
		Short: "Change the number of desktops in a pool",
		Long: `Change the number of desktops in a pool.

A pool grows by clones of its template. It shrinks by free desktops, the newest
first. A desktop that somebody has is never deleted, and home disks stay. If too
few desktops are free, the pool gets as small as it can, and this command fails.

A free desktop of a persistent pool can have the files of the person before.
Corral deletes only those that nobody ever had. --delete-used deletes the others
too. That includes the free desktops that an older Corral made: it left no mark
that nobody had them.

A persistent pool of an older Corral does not know its template. Name it with
--from the first time that the pool grows.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			pool, ns, out := args[0], nsOrDefault(), cmd.OutOrStdout()
			done, err := vdi.ScalePool(ns, pool, opts)
			for _, line := range []struct {
				what  string
				names []string
			}{{"added", done.Added}, {"deleted", done.Deleted}} {
				for _, name := range line.names {
					if _, werr := fmt.Fprintf(out, "  %-24s %s\n", name, line.what); werr != nil {
						return werr
					}
				}
			}
			if regErr := registerMembers(ns, done); regErr != nil && err == nil {
				err = regErr
			}
			if err != nil {
				if left := done.Left(); left != "" {
					err = fmt.Errorf("%w\n%s", err, left)
				}
				if len(done.Used) > 0 {
					err = fmt.Errorf("%w\nto delete free desktops with the files on them: --delete-used", err)
				}
				return err
			}
			_, err = fmt.Fprintf(out, "pool %q has %d desktops\n", pool, done.Size)
			return err
		},
	}
	c.Flags().IntVar(&opts.Size, "size", 0, "Number of desktops that the pool should have")
	c.Flags().StringVar(&opts.From, "from", "", "VM to clone, for a persistent pool that does not know its template")
	c.Flags().BoolVar(&opts.DeleteUsed, "delete-used", false, "Also delete free persistent desktops that somebody had or may have had, with the files on them (home disks stay)")
	if err := c.MarkFlagRequired("size"); err != nil {
		panic(err) // the flag is defined above
	}
	return c
}

// registerMembers keeps Corral's list of VMs in step with the pool.
func registerMembers(ns string, done vdi.PoolScale) error {
	if len(done.Added)+len(done.Deleted) == 0 {
		return nil
	}
	store, err := registry.NewStore()
	if err != nil {
		return fmt.Errorf("the pool changed, but opening the registry failed: %w", err)
	}
	ref := func(name string) types.InstanceRef {
		return types.InstanceRef{Backend: "kubevirt", Context: config.KubeContext(), Namespace: ns, Name: name}
	}
	for _, name := range done.Added {
		if err := store.SetRef(ref(name), types.RegistryEntry{}); err != nil {
			return fmt.Errorf("the pool changed, but saving %s in the registry failed: %w", name, err)
		}
	}
	for _, name := range done.Deleted {
		if err := store.RemoveRef(ref(name)); err != nil {
			return fmt.Errorf("the pool changed, but removing %s from the registry failed: %w", name, err)
		}
	}
	return nil
}

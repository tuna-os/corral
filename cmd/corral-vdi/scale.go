package main

import (
	"errors"
	"fmt"
	"io"

	"github.com/spf13/cobra"
	"github.com/tuna-os/corral/pkg/config"
	"github.com/tuna-os/corral/pkg/registry"
	"github.com/tuna-os/corral/pkg/types"
	"github.com/tuna-os/corral/pkg/vdi"
)

func poolScaleCmd() *cobra.Command {
	var opts vdi.ScaleOpts
	var rule struct{ min, max, ready, busyMin int }
	var busy string
	var fixed bool
	c := &cobra.Command{
		Use:   "scale <name>",
		Short: "Change the number of desktops in a pool, or let it change by itself",
		Long: `Change the number of desktops in a pool, or let it change by itself.

With --size, the pool has that many desktops until somebody changes it. It grows
by clones of its template. It shrinks by free desktops, the newest first. A
desktop that somebody has is never deleted, and home disks stay. If too few
desktops are free, the pool gets as small as it can, and this command fails.

With --min, --max and --ready, the pool changes its size by itself: it has the
desktops that people have and --ready more, at least --min and at most --max.
The broker in corral web does that, so it must run (CORRAL_VDI_BROKER=1). Such a
pool needs a --max. It has no --size: --fixed ends the scaling, and the pool
keeps the desktops that it has, or gets the --size that you give with it.

--busy gives such a pool more desktops for some hours of the week, so that they
are there before the people are. In these hours, --busy-min is the minimum.
--busy none ends that.

A free desktop of a persistent pool can have the files of the person before.
Corral deletes only those that nobody ever had. --delete-used deletes the others
too. That includes the free desktops that an older Corral made: it left no mark
that nobody had them. In a pool that scales by itself, --delete-used deletes the
free desktops that are too many now.

A persistent pool of an older Corral does not know its template. Name it with
--from the first time that the pool grows.`,
		Example: `  corral vdi pool scale devpool --size 10
  corral vdi pool scale devpool --min 5 --max 40 --ready 3
  corral vdi pool scale devpool --busy "mon-fri 07:00-10:00 Europe/Berlin" --busy-min 30
  corral vdi pool scale devpool --fixed --size 10`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			pool, ns, out := args[0], nsOrDefault(), cmd.OutOrStdout()
			set := cmd.Flags().Changed
			change := vdi.ScaleChange{From: opts.From}
			for flag, to := range map[string]struct {
				field **int
				value *int
			}{"min": {&change.Min, &rule.min}, "max": {&change.Max, &rule.max}, "ready": {&change.Ready, &rule.ready}, "busy-min": {&change.BusyMin, &rule.busyMin}} {
				if set(flag) {
					*to.field = to.value
				}
			}
			if set("busy") {
				if busy == "none" {
					busy = ""
				}
				change.Busy = &busy
			}
			scales := change != (vdi.ScaleChange{From: opts.From})
			switch {
			case scales && (set("size") || fixed || opts.DeleteUsed):
				return errors.New("--min, --max, --ready and --busy let the pool change its size by itself: they do not go with --size, --fixed or --delete-used")
			case scales:
				r, err := vdi.SetScaling(ns, pool, change)
				if err != nil {
					return err
				}
				_, err = fmt.Fprintf(out, "pool %q changes its size by itself: %s\n", pool, r)
				return err
			case fixed:
				if err := vdi.FixSize(ns, pool); err != nil {
					return err
				}
				if !set("size") {
					_, err := fmt.Fprintf(out, "pool %q keeps the desktops that it has\n", pool)
					return err
				}
			case !set("size") && opts.DeleteUsed:
				done, err := vdi.TrimPool(ns, pool)
				return printScale(out, ns, pool, done, err)
			case !set("size"):
				return errors.New("say how many desktops the pool should have: --size, or --max with --min and --ready for a pool that changes its size by itself")
			}
			done, err := vdi.ScalePool(ns, pool, opts)
			if errors.Is(err, vdi.ErrPoolScales) {
				err = fmt.Errorf("%w\nto end that: corral vdi pool scale %s --fixed --size %d", err, pool, opts.Size)
			}
			return printScale(out, ns, pool, done, err)
		},
	}
	c.Flags().IntVar(&opts.Size, "size", 0, "Number of desktops that the pool should have")
	c.Flags().IntVar(&rule.min, "min", 0, "Fewest desktops of a pool that changes its size by itself (1 if you do not say it)")
	c.Flags().IntVar(&rule.max, "max", 0, "Most desktops of a pool that changes its size by itself")
	c.Flags().IntVar(&rule.ready, "ready", 0, "Free desktops that such a pool keeps for the next people (1 if you do not say it)")
	c.Flags().StringVar(&busy, "busy", "", "Days, hours and time zone in which such a pool has more desktops, or none")
	c.Flags().IntVar(&rule.busyMin, "busy-min", 0, "Fewest desktops in the hours of --busy")
	c.Flags().BoolVar(&fixed, "fixed", false, "The pool does not change its size by itself any more")
	c.Flags().StringVar(&opts.From, "from", "", "VM to clone, for a persistent pool that does not know its template")
	c.Flags().BoolVar(&opts.DeleteUsed, "delete-used", false, "Also delete free persistent desktops that somebody had or may have had, with the files on them (home disks stay)")
	return c
}

// printScale says what a scale did, and how to go on after an error.
func printScale(out io.Writer, ns, pool string, done vdi.PoolScale, err error) error {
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

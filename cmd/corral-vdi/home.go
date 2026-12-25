package main

import (
	"fmt"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"github.com/tuna-os/corral/pkg/vdi"
)

func homeCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "home",
		Short: "List and delete the home disks of people",
	}
	c.AddCommand(homeListCmd(), homeDeleteCmd())
	return c
}

func homeListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list [pool]",
		Short: "List home disks, of one pool or of all",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			pool := ""
			if len(args) == 1 {
				pool = args[0]
			}
			homes, err := vdi.ListHomes(nsOrDefault(), pool)
			if err != nil {
				return err
			}
			if len(homes) == 0 {
				_, err := fmt.Fprintln(cmd.OutOrStdout(), "No home disks found.")
				return err
			}
			w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
			if _, err := fmt.Fprintln(w, "NAME\tPOOL\tPERSON\tSIZE\tDESKTOP"); err != nil {
				return err
			}
			for _, h := range homes {
				desktop := h.Member
				if desktop == "" {
					desktop = "-"
				}
				if _, err := fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", h.Name, h.Pool, h.Owner, h.Size, desktop); err != nil {
					return err
				}
			}
			return w.Flush()
		},
	}
}

func homeDeleteCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "delete <name>",
		Short: "Delete one home disk and all files on it",
		Long: `Delete one home disk and all files on it. "corral vdi home list" shows the
names. A disk that a desktop has is refused: release the desktop first.

This is the only command of Corral that deletes a home disk.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ns, name := nsOrDefault(), args[0]
			homes, err := vdi.ListHomes(ns, "")
			if err != nil {
				return err
			}
			owner := ""
			for _, h := range homes {
				if h.Name == name {
					owner = fmt.Sprintf(" of %s in pool %s", h.Owner, h.Pool)
				}
			}
			if owner == "" {
				return fmt.Errorf("%w: %s in ns/%s", vdi.ErrNoHome, name, ns)
			}
			if !assumeYes {
				if _, err := fmt.Fprintf(cmd.ErrOrStderr(), "All files on home disk %s%s will be gone. Type its name to delete it: ", name, owner); err != nil {
					return err
				}
				var answer string
				if _, err := fmt.Fscanln(cmd.InOrStdin(), &answer); err != nil || answer != name {
					return fmt.Errorf("home disk %s was not deleted", name)
				}
			}
			if err := vdi.DeleteHome(ns, name); err != nil {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "home disk %s deleted\n", name)
			return err
		},
	}
	c.Flags().BoolVarP(&assumeYes, "yes", "y", false, "Do not ask")
	return c
}

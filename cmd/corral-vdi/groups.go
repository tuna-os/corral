package main

import (
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"github.com/tuna-os/corral/pkg/vdi"
)

// groupCmd manages the list of groups in Corral, for sign-ins that send no
// groups: Tailscale, passkeys and passwords.
func groupCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "group",
		Short: "Manage the groups that a pool can allow",
		Long: `Manage the list of groups in Corral, the ConfigMap corral-vdi-groups in the
namespace of the pools. A pool names a group with
corral vdi pool set POOL --allow group:NAME.

The list works with each kind of sign-in. If a group on it has the name of a
group of the OIDC sign-in, only the people on the list are in it.

A login is what GET /api/whoami shows, or the verified email of an OIDC sign-in.`,
	}
	c.AddCommand(
		&cobra.Command{
			Use:   "list",
			Short: "List the groups and their people",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error {
				list, err := vdi.GroupsOf(nsOrDefault())
				if err != nil {
					return err
				}
				return printGroups(cmd.OutOrStdout(), list.Groups)
			},
		},
		&cobra.Command{
			Use:   "add <group> <login>...",
			Short: "Add people to a group, and make the group if it is new",
			Args:  cobra.MinimumNArgs(2),
			RunE: func(_ *cobra.Command, args []string) error {
				return vdi.AddToGroup(nsOrDefault(), args[0], args[1:])
			},
		},
		&cobra.Command{
			Use:   "remove <group> <login>...",
			Short: "Take people out of a group (the group stays)",
			Args:  cobra.MinimumNArgs(2),
			RunE: func(_ *cobra.Command, args []string) error {
				return vdi.RemoveFromGroup(nsOrDefault(), args[0], args[1:])
			},
		},
		&cobra.Command{
			Use:   "delete <group>",
			Short: "Delete a group that no pool uses",
			Args:  cobra.ExactArgs(1),
			RunE: func(_ *cobra.Command, args []string) error {
				return vdi.DeleteGroup(nsOrDefault(), args[0])
			},
		},
	)
	return c
}

func printGroups(out io.Writer, groups map[string][]string) error {
	if len(groups) == 0 {
		_, err := fmt.Fprintln(out, "No groups found.")
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(groups)) {
		people := strings.Join(groups[name], ", ")
		if people == "" {
			people = "nobody"
		}
		if _, err := fmt.Fprintf(out, "%s: %s\n", name, people); err != nil {
			return err
		}
	}
	return nil
}

// noteGroups says which groups in allow are not on the list of Corral. That is
// right for a group of the OIDC sign-in, and else it is a typing error.
func noteGroups(out io.Writer, allow []string) error {
	var list vdi.GroupList
	for _, entry := range allow {
		name, isGroup := strings.CutPrefix(entry, "group:")
		if !isGroup {
			continue
		}
		if !list.Found {
			var err error
			if list, err = vdi.GroupsOf(nsOrDefault()); err != nil {
				return err
			}
		}
		if _, ours := list.Groups[name]; !ours {
			if _, err := fmt.Fprintf(out, "group %q is not on Corral's list, so it is the group of the OIDC sign-in\n", name); err != nil {
				return err
			}
		}
	}
	return nil
}

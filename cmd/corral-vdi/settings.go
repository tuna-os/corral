package main

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/tuna-os/corral/pkg/vdi"
)

// poolSetting is one setting that an admin can change. It is a flag of `pool
// set` and a line of `pool show`.
type poolSetting struct {
	flag, usage string
	get         func(vdi.PoolSettings) string
	// set takes what the admin typed. An empty value takes the setting away.
	set func(s *vdi.PoolSettings, value string) error
}

// poolSettings are all of them. A setting belongs here only when something acts
// on it: `pool set` must not accept a limit that nobody keeps. How to add one is
// at the top of pkg/vdi/poolsettings.go.
var poolSettings = []poolSetting{
	{
		flag:  "description",
		usage: "What the pool is for, in one line",
		get:   func(s vdi.PoolSettings) string { return s.Description },
		set: func(s *vdi.PoolSettings, value string) error {
			s.Description = strings.TrimSpace(value)
			return nil
		},
	},
}

func poolSetCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "set <name>",
		Short: "Change the settings of a pool",
		Long: `Change the settings of a pool. They are in the ConfigMap
corral-vdi-pool-<name>. An empty value takes a setting away.

A pool of an older Corral has no settings. The first change makes them.`,
		Args: cobra.ExactArgs(1),
	}
	values, flags := map[string]*string{}, []string{}
	for _, s := range poolSettings {
		values[s.flag] = c.Flags().String(s.flag, "", s.usage)
		flags = append(flags, s.flag)
	}
	c.MarkFlagsOneRequired(flags...)
	c.RunE = func(cmd *cobra.Command, args []string) error {
		_, err := vdi.ChangeSettings(nsOrDefault(), args[0], func(settings *vdi.PoolSettings) error {
			for _, s := range poolSettings {
				if !cmd.Flags().Changed(s.flag) {
					continue
				}
				if err := s.set(settings, *values[s.flag]); err != nil {
					return fmt.Errorf("--%s: %w", s.flag, err)
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(cmd.OutOrStdout(), "pool %q changed\n", args[0])
		return err
	}
	return c
}

func poolShowCmd() *cobra.Command {
	var asJSON bool
	c := &cobra.Command{
		Use:   "show <name>",
		Short: "Show the settings and the state of a pool",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			info, err := vdi.DescribePool(nsOrDefault(), args[0])
			if err != nil {
				return err
			}
			if asJSON {
				enc := json.NewEncoder(cmd.OutOrStdout())
				enc.SetIndent("", "  ")
				return enc.Encode(info)
			}
			return printPool(cmd.OutOrStdout(), info)
		},
	}
	c.Flags().BoolVar(&asJSON, "json", false, "Print it as JSON")
	return c
}

func printPool(out io.Writer, p vdi.PoolInfo) error {
	var b strings.Builder
	line := func(name, value string) { fmt.Fprintf(&b, "  %-14s %s\n", name, value) }
	fmt.Fprintf(&b, "%s  (ns/%s)\n", p.Name, p.Namespace)
	for _, s := range poolSettings {
		value := ""
		if p.Settings != nil {
			value = s.get(*p.Settings)
		}
		if value == "" {
			value = "-"
		}
		line(s.flag, value)
	}
	from := p.Source.From
	if from == "" {
		from = "unknown"
	}
	line("made from", from)
	line("mode", p.Source.Mode)
	home := "no"
	if h := p.Source.Home; h != nil {
		home = h.Size
		if h.StorageClass != "" {
			home += ", " + h.StorageClass
		}
	}
	line("home disks", home)
	accounts := "no"
	if p.Source.Accounts {
		accounts = "yes"
	}
	line("accounts", accounts)
	line("desktops", fmt.Sprintf("%d: %d in use, %d free, %d reserved for an update", p.Members, p.Claimed, p.Free, p.Reserved))
	if p.Settings != nil && p.Settings.Scale != nil {
		line("size", "by itself: "+p.Settings.Scale.String())
		if p.Status != nil && p.Status.Scaling != nil {
			if r := p.Status.Scaling; r.Reason != "" {
				line("", "error: "+r.Reason)
				if r.NextTry != nil {
					line("", fmt.Sprintf("failed %d times, next try at %s", r.Failures, r.NextTry.Format(time.RFC3339)))
				}
			}
		}
	}
	if p.Status != nil && p.Status.Change != "" {
		line("last change", fmt.Sprintf("%s, %s", p.Status.Change, p.Status.ObservedAt.Format(time.RFC3339)))
		for _, e := range p.Status.Errors {
			line("", "error: "+e)
		}
	}
	if p.Settings == nil {
		b.WriteString("An older Corral made this pool, so it has no settings. corral vdi pool set makes them.\n")
	}
	_, err := io.WriteString(out, b.String())
	return err
}

// withEmptyPools adds the pools that have settings and no members.
func withEmptyPools(pools []vdi.Pool) ([]vdi.Pool, error) {
	configs, err := vdi.ListPoolSettings("")
	have := map[string]bool{}
	for _, p := range pools {
		have[p.Namespace+"/"+p.Name] = true
	}
	for _, c := range configs {
		if !have[c.Namespace+"/"+c.Name] {
			pools = append(pools, vdi.Pool{Name: c.Name, Namespace: c.Namespace})
		}
	}
	return pools, err
}

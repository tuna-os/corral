package main

import (
	"encoding/json"
	"errors"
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
	// list says that the flag can be given more than once. set gets the values
	// with commas between them.
	list bool
	// apply makes a change reach the desktops that are there. It runs after the
	// settings are written, also when they were so before.
	apply func(out io.Writer, namespace, pool string) error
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
	{
		flag:  "idle",
		usage: "Close the consoles of a desktop that nobody used for this long, such as 30m",
		get:   func(s vdi.PoolSettings) string { return s.Idle },
		set: func(s *vdi.PoolSettings, value string) error {
			s.Idle = strings.TrimSpace(value)
			_, err := s.IdleTime()
			return err
		},
	},
	{
		flag:  "disconnect",
		usage: "How long a desktop runs on after its last console closed, such as 8h, or never to let it run. Then a persistent desktop stops, and an ephemeral one is made again",
		get:   func(s vdi.PoolSettings) string { return s.Disconnect },
		set: func(s *vdi.PoolSettings, value string) error {
			s.Disconnect = strings.TrimSpace(value)
			_, err := s.DisconnectTime()
			return err
		},
	},
	{
		flag:  "rule",
		usage: "Turn something off for all desktops of the pool, such as clipboard=off: " + strings.Join(vdi.RuleNames, ", ") + ". =on takes the rule away. Can be repeated",
		get: func(s vdi.PoolSettings) string {
			var off []string
			for _, what := range s.RulesOff() {
				off = append(off, what+"=off")
			}
			return strings.Join(off, ", ")
		},
		set:   (*vdi.PoolSettings).SetRules,
		list:  true,
		apply: applyRules,
	},
}

func applyRules(out io.Writer, namespace, pool string) error {
	later, err := vdi.ApplyPoolRules(namespace, pool)
	if len(later) > 0 {
		if _, printErr := fmt.Fprintf(out, "these desktops get the rules for the clipboard when they start next: %s\n", strings.Join(later, ", ")); printErr != nil {
			return errors.Join(err, printErr)
		}
	}
	if err != nil {
		return fmt.Errorf("the rules are in the settings, but not yet on every desktop; run the command again: %w", err)
	}
	return nil
}

func poolSetCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "set <name>",
		Short: "Change the settings of a pool",
		Long: `Change the settings of a pool. They are in the ConfigMap
corral-vdi-pool-<name>. An empty value takes a setting away.

--allow says who may use the pool in corral web: a login, or a group such as
group:design. Give it once for each. The new list takes the place of the old one.
--everybody opens the pool to everybody who signs in. The
groups are those of the OIDC sign-in and those of corral vdi group.

A pool of an older Corral has no settings. The first change makes them.`,
		Args: cobra.ExactArgs(1),
	}
	values, flags := map[string]func() string{}, []string{}
	for _, s := range poolSettings {
		if s.list {
			all := c.Flags().StringSlice(s.flag, nil, s.usage)
			values[s.flag] = func() string { return strings.Join(*all, ",") }
		} else {
			one := c.Flags().String(s.flag, "", s.usage)
			values[s.flag] = func() string { return *one }
		}
		flags = append(flags, s.flag)
	}
	var allow []string
	var everybody bool
	c.Flags().StringArrayVar(&allow, "allow", nil, "Who may use the pool: a login or group:NAME; give it once for each")
	c.Flags().BoolVar(&everybody, "everybody", false, "Open the pool to everybody who signs in")
	c.MarkFlagsOneRequired(append(flags, "allow", "everybody")...)
	c.MarkFlagsMutuallyExclusive("allow", "everybody")
	c.RunE = func(cmd *cobra.Command, args []string) error {
		apply := func(settings *vdi.PoolSettings) error {
			for _, s := range poolSettings {
				if !cmd.Flags().Changed(s.flag) {
					continue
				}
				if err := s.set(settings, values[s.flag]()); err != nil {
					return fmt.Errorf("--%s: %w", s.flag, err)
				}
			}
			return nil
		}
		var err error
		if cmd.Flags().Changed("allow") || everybody {
			_, err = vdi.SetAccess(nsOrDefault(), args[0], allow, apply)
		} else {
			_, err = vdi.ChangeSettings(nsOrDefault(), args[0], apply)
		}
		if err != nil {
			return err
		}
		for _, s := range poolSettings {
			if s.apply != nil && cmd.Flags().Changed(s.flag) {
				if err := s.apply(cmd.OutOrStdout(), nsOrDefault(), args[0]); err != nil {
					return err
				}
			}
		}
		if err := noteGroups(cmd.OutOrStdout(), allow); err != nil {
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
	who := "everybody who signs in"
	if p.Settings != nil && len(p.Settings.Allow) > 0 {
		who = strings.Join(p.Settings.Allow, "\n"+strings.Repeat(" ", 17)) + "\n" + strings.Repeat(" ", 17) + "and the admins"
	}
	line("for", who)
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

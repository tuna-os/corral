package cmd

import (
	"errors"
	"fmt"
	"os"

	"github.com/spf13/cobra"
	"github.com/tuna-os/corral/pkg/plugin"
)

var pluginCmd = &cobra.Command{
	Use:   "plugin",
	Short: "Manage Corral extensions (plugins)",
	Long: `Browse, install, and remove Corral extensions.

Plugins are standalone executables named "corral-<name>" in
~/.local/share/corral/plugins. Once installed, run them as "corral <name> …".
The marketplace is a curated index of installable plugins.`,
	Example: `  corral plugin search
  corral plugin install bootc
  corral bootc create myvm --image bluefin
  corral plugin list`,
}

var pluginListCmd = &cobra.Command{
	Use:   "list",
	Short: "List installed plugins",
	RunE: func(cmd *cobra.Command, args []string) error {
		ps := plugin.Installed()
		if len(ps) == 0 {
			fmt.Println("No plugins installed. Browse: corral plugin search")
			return nil
		}
		for _, p := range ps {
			fmt.Printf("%-16s %s\n", p.Name, p.Path)
		}
		return nil
	},
}

var pluginSearchCmd = &cobra.Command{
	Use:   "search [term]",
	Short: "Search the marketplace",
	Args:  cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		idx, errs := plugin.FetchAll()
		for _, err := range errs {
			fmt.Fprintln(os.Stderr, "warning:", err)
		}
		if len(idx.Plugins) == 0 && len(errs) > 0 {
			return fmt.Errorf("all marketplaces failed")
		}
		term := ""
		if len(args) == 1 {
			term = args[0]
		}
		fmt.Printf("%-14s %-12s %-9s %-12s %s\n", "NAME", "VERSION", "STATUS", "SOURCE", "DESCRIPTION")
		for _, e := range idx.Plugins {
			if term != "" && !contains(e.Name+" "+e.Description, term) {
				continue
			}
			status := "available"
			if plugin.IsInstalled(e.Name) {
				status = "installed"
			}
			fmt.Printf("%-14s %-12s %-9s %-12s %s\n", e.Name, e.Version, status, e.Source, e.Description)
		}
		return nil
	},
}

var pluginInstallCmd = &cobra.Command{
	Use:   "install <name>",
	Short: "Install a plugin from the marketplace",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		idx, errs := plugin.FetchAll()
		if len(idx.Plugins) == 0 && len(errs) > 0 {
			return errs[0]
		}
		e, err := idx.Resolve(args[0])
		if errors.Is(err, plugin.ErrPluginNotFound) {
			if source := plugin.KnownSourceOf(args[0]); source != "" {
				return fmt.Errorf("%s comes from the marketplace %s, which you have not added; add it with `corral marketplace add %s`, then try again", args[0], source, source)
			}
			return fmt.Errorf("no plugin %q in the marketplace (corral plugin search)", args[0])
		}
		if err != nil {
			return err
		}
		pin, _ := cmd.Flags().GetBool("pin")
		accept, _ := cmd.Flags().GetBool("accept-permissions")
		if len(e.Permissions) > 0 && !accept {
			return fmt.Errorf("%s requests permissions %v; inspect with `corral plugin info %s`, then repeat with --accept-permissions", e.Name, e.Permissions, args[0])
		}
		if e.Unverified {
			fmt.Fprintln(os.Stderr, "warning: installing a legacy pre-v2 entry with no artifact checksum; migrate this publisher to marketplace v2")
		}
		if err := e.InstallPinned(pin); err != nil {
			return err
		}
		fmt.Printf("Installed %s %s → run `corral %s`\n", e.Name, e.Version, e.Name)
		return nil
	},
}

var pluginInfoCmd = &cobra.Command{Use: "info <name>", Short: "Show marketplace and installed metadata", Args: cobra.ExactArgs(1), RunE: func(_ *cobra.Command, args []string) error {
	idx, _ := plugin.FetchAll()
	e := idx.Find(args[0])
	state, _ := plugin.ReadState(args[0])
	if e == nil && state.Name == "" {
		return fmt.Errorf("plugin %q not found", args[0])
	}
	if e != nil {
		fmt.Printf("Name: %s\nVersion: %s\nSource: %s\nPublisher: %s\nLicense: %s\nRequires Corral: %s\nCapabilities: %v\nPermissions: %v\n", e.Name, e.Version, e.Source, e.Publisher.Name, e.License, e.Corral, e.Capabilities, e.Permissions)
	}
	if state.Name != "" {
		fmt.Printf("Installed: %s (pinned: %v, sha256: %s)\n", state.Version, state.Pinned, state.SHA256)
		if state.Signer != nil {
			fmt.Printf("Signed by: %s (issuer %s)\nSBOM sha256: %s\n", state.Signer.Identity, state.Signer.Issuer, state.SBOMSHA256)
		}
		if meta, err := plugin.Inspect(args[0]); err == nil {
			fmt.Printf("Runtime API: %s\nRuntime capabilities: %v\n", meta.API, meta.Capabilities)
		}
	}
	return nil
}}

var pluginUpdateCmd = &cobra.Command{Use: "update [name]", Short: "Update one plugin, or every unpinned plugin", Args: cobra.MaximumNArgs(1), RunE: func(_ *cobra.Command, args []string) error {
	idx, errs := plugin.FetchAll()
	if len(idx.Plugins) == 0 && len(errs) > 0 {
		return errs[0]
	}
	updated := 0
	for _, p := range plugin.Installed() {
		if len(args) == 1 && p.Name != args[0] {
			continue
		}
		state, err := plugin.ReadState(p.Name)
		if err != nil {
			fmt.Fprintf(os.Stderr, "warning: %s has no state manifest; reinstall it\n", p.Name)
			continue
		}
		if state.Pinned {
			fmt.Printf("%s pinned at %s\n", p.Name, state.Version)
			continue
		}
		key := p.Name
		if state.Source != "" {
			key = state.Source + "/" + p.Name
		}
		e, err := idx.Resolve(key)
		if errors.Is(err, plugin.ErrPluginNotFound) {
			fmt.Fprintf(os.Stderr, "warning: %s not found in source %s\n", p.Name, state.Source)
			continue
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "warning: %s not updated: %v\n", p.Name, err)
			continue
		}
		if !e.Supersedes(state) {
			continue
		}
		if err := e.InstallPinned(false); err != nil {
			return err
		}
		if e.Version == state.Version {
			fmt.Printf("Updated %s %s (new build)\n", p.Name, e.Version)
		} else {
			fmt.Printf("Updated %s %s → %s\n", p.Name, state.Version, e.Version)
		}
		updated++
	}
	if updated == 0 {
		fmt.Println("All selected plugins are up to date.")
	}
	return nil
}}

func pinCmd(pinned bool) *cobra.Command {
	verb := "pin"
	if !pinned {
		verb = "unpin"
	}
	return &cobra.Command{Use: verb + " <name>", Args: cobra.ExactArgs(1), RunE: func(_ *cobra.Command, args []string) error { return plugin.SetPinned(args[0], pinned) }}
}

var marketplaceCmd = &cobra.Command{Use: "marketplace", Aliases: []string{"source", "sources"}, Short: "Manage plugin marketplace sources"}
var marketplaceListCmd = &cobra.Command{Use: "list", Args: cobra.NoArgs, Run: func(*cobra.Command, []string) {
	for _, s := range plugin.Sources() {
		verification := "verified"
		switch {
		case s.AllowUnverified:
			verification = "unverified"
		case s.TrustAnchor() != nil:
			verification = "signed"
		}
		fmt.Printf("%-16s %-7v %-10s %s\n", s.Name, s.Enabled, verification, s.URL)
	}
}}
var marketplaceAddCmd = &cobra.Command{Use: "add <name> [https-url]", Short: "Add a marketplace; one that Corral knows, such as tuna-os, needs only its name", Args: cobra.RangeArgs(1, 2), RunE: func(cmd *cobra.Command, args []string) error {
	allowUnverified, _ := cmd.Flags().GetBool("allow-unverified")
	identity, _ := cmd.Flags().GetString("signer-identity")
	issuer, _ := cmd.Flags().GetString("signer-issuer")
	if len(args) == 1 {
		known, ok := plugin.KnownSource(args[0])
		if !ok {
			return fmt.Errorf("corral does not know a marketplace %q; give its URL too", args[0])
		}
		if allowUnverified || identity != "" || issuer != "" {
			return fmt.Errorf("corral knows the signer of %s; to set another, give the URL too", args[0])
		}
		if err := plugin.AddSource(known); err != nil {
			return err
		}
		fmt.Printf("Added %s: %s\nSigned by: %s\n", known.Name, known.URL, known.Signer.Identity)
		return nil
	}
	if allowUnverified {
		fmt.Fprintf(os.Stderr, "warning: %s may serve a pre-v2 index — plugins from it install with no publisher, license or checksum verification\n", args[0])
	}
	source := plugin.Source{Name: args[0], URL: args[1], Enabled: true, AllowUnverified: allowUnverified}
	if identity != "" || issuer != "" {
		source.Signer = &plugin.Signer{Identity: identity, Issuer: issuer}
	}
	return plugin.AddSource(source)
}}
var marketplaceRemoveCmd = &cobra.Command{Use: "remove <name>", Args: cobra.ExactArgs(1), RunE: func(_ *cobra.Command, args []string) error { return plugin.RemoveSource(args[0]) }}
var marketplaceValidateCmd = &cobra.Command{Use: "validate <index.json>", Args: cobra.ExactArgs(1), RunE: func(_ *cobra.Command, args []string) error {
	if err := plugin.ValidateIndexFile(args[0]); err != nil {
		return err
	}
	fmt.Println("marketplace index is valid")
	return nil
}}

func marketplaceToggle(enabled bool) *cobra.Command {
	verb := "enable"
	if !enabled {
		verb = "disable"
	}
	return &cobra.Command{Use: verb + " <name>", Args: cobra.ExactArgs(1), RunE: func(_ *cobra.Command, args []string) error { return plugin.SetSourceEnabled(args[0], enabled) }}
}

var pluginRemoveCmd = &cobra.Command{
	Use:     "remove <name>",
	Aliases: []string{"uninstall", "rm"},
	Short:   "Remove an installed plugin",
	Args:    cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := plugin.Remove(args[0]); err != nil {
			return err
		}
		fmt.Printf("Removed %s\n", args[0])
		return nil
	},
}

func init() {
	rootCmd.AddCommand(pluginCmd)
	pluginInstallCmd.Flags().Bool("pin", false, "Pin this version and exclude it from updates")
	pluginInstallCmd.Flags().Bool("accept-permissions", false, "Accept the permissions declared by this plugin")
	marketplaceAddCmd.Flags().Bool("allow-unverified", false, "Accept a pre-v2 index from this source: no publisher, license or artifact checksums")
	marketplaceAddCmd.Flags().String("signer-identity", "", "Require artifacts keylessly signed (Sigstore) by this exact certificate identity, with an attested SPDX SBOM")
	marketplaceAddCmd.Flags().String("signer-issuer", "", "OIDC issuer of --signer-identity, e.g. https://token.actions.githubusercontent.com")
	marketplaceCmd.AddCommand(marketplaceListCmd, marketplaceAddCmd, marketplaceRemoveCmd, marketplaceValidateCmd, marketplaceToggle(true), marketplaceToggle(false))
	pluginCmd.AddCommand(pluginListCmd, pluginSearchCmd, pluginInstallCmd, pluginRemoveCmd, pluginInfoCmd, pluginUpdateCmd, pinCmd(true), pinCmd(false))
	rootCmd.AddCommand(marketplaceCmd)
}

func contains(haystack, needle string) bool {
	h, n := []rune(haystack), []rune(needle)
	if len(n) == 0 {
		return true
	}
	lower := func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + 32
		}
		return r
	}
	for i := 0; i+len(n) <= len(h); i++ {
		ok := true
		for j := range n {
			if lower(h[i+j]) != lower(n[j]) {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

// corral-vdi is the VDI Corral plugin: Phase 1 of RFC-0001
// (docs/rfc/0001-vdi-plugin.md) — static desktop pools with manual
// assignment, built by cloning an already-built "golden" VM N times
// (kubevirt.Client.Clone) and tracking assignment as plain labels on the
// VM object, not a new CRD. Installed via the marketplace
// (`corral plugin install vdi`) and invoked as `corral vdi`.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"

	"github.com/spf13/cobra"
	"github.com/tuna-os/corral/pkg/backend"
	"github.com/tuna-os/corral/pkg/config"
	"github.com/tuna-os/corral/pkg/kubevirt"
	"github.com/tuna-os/corral/pkg/plugin/sdk"
	"github.com/tuna-os/corral/pkg/qemu"
	"github.com/tuna-os/corral/pkg/registry"
	"github.com/tuna-os/corral/pkg/types"
	"github.com/tuna-os/corral/pkg/usbattach"
	"github.com/tuna-os/corral/pkg/vdi"
)

var (
	namespace   string
	contextName string
	assumeYes   bool
)

func nsOrDefault() string {
	if namespace != "" {
		return namespace
	}
	return kubevirt.DefaultNamespace
}

func rootCmd() *cobra.Command {
	root := &cobra.Command{
		Use: "vdi",
		// The runners below read the active context, so it is set once here and
		// no command can forget it.
		PersistentPreRunE: func(*cobra.Command, []string) error { return backend.UseContext(contextName) },
		Short:             "Desktop pools — VDI desktop pools, manual assignment, and native USB redirection",
		Long: `Desktop pools built from an already-built "golden" VM (made the normal way,
via corral create / corral bootc / corral-windows). Pool members are clones
of that VM; assignment is a label on the VM object, not a new CRD — see
docs/rfc/0001-vdi-plugin.md for the design and what's still ahead of this
first slice (self-serve claim, idle reclaim, GPU pools).

"ct-pool" manages CT-backed ephemeral Linux desktop pools: a declarative pool
definition, a reconciler, and release-recreates-from-image semantics (see
docs/vdi-ct-pools.md).`,
	}
	root.PersistentFlags().StringVarP(&namespace, "namespace", "n", "", "Namespace (default: corral's default)")
	root.PersistentFlags().StringVar(&contextName, "context", "", "Corral context to act on (default: the selected context)")
	root.AddCommand(poolCmd(), assignCmd(), unassignCmd(), connectCmd(), usbCmd(), homeCmd(), groupCmd(), ctPoolCmd())
	return root
}

func poolCmd() *cobra.Command {
	pool := &cobra.Command{
		Use:   "pool",
		Short: "Manage desktop pools",
	}
	pool.AddCommand(poolCreateCmd(), poolScaleCmd(), poolUpdateCmd(), poolListCmd(), poolShowCmd(), poolSetCmd(), poolDeleteCmd())
	return pool
}

func poolCreateCmd() *cobra.Command {
	var from string
	var size int
	var ephemeral, accounts bool
	var golden goldenImage
	var home vdi.HomeSettings
	var allow []string
	var everybody bool
	c := &cobra.Command{
		Use:   "create <name>",
		Short: "Create a pool from an existing VM or a bootc image",
		Long: `Create a pool of <size> clones.

Say who may use it in corral web: --allow names a login, or a group such as
group:design, and can be given more than once. --everybody lets in everybody who
signs in. corral vdi pool set changes it later.

--from clones a VM that you made. Clones of a VM that has run share its machine
ID and its SSH host keys.

--image builds a VM named <name>-golden from a bootc image and clones that. It
never runs, so each member gets its own identity. Keep it: --ephemeral makes
members again from it. This needs the bootc plugin.

--home-size gives each person a disk of their own. It is on whichever desktop
the person gets, as the home folders. With --image, Corral prepares the image
for that. A VM for --from must mount the disk itself: docs/vdi.md, "Home disks".

--accounts gives each person an account of their own, which the desktop signs in
by itself, without a password. Who may open the console of a desktop is then all
that protects it. The broker refuses such a pool until CORRAL_ADMINS is set. It
needs --ephemeral and an image with GDM. A VM for --from must be built with
corral bootc create --session-disk: docs/vdi.md, "Accounts".`,
		Args: cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			name := args[0]
			ns := nsOrDefault()
			if size < 1 {
				return fmt.Errorf("--size must be >= 1") // before a build that takes minutes
			}
			opts := vdi.CreateOpts{Name: name, Namespace: ns, Size: size, Ephemeral: ephemeral, Accounts: accounts, Allow: allow}
			if accounts && !ephemeral {
				return fmt.Errorf("--accounts needs --ephemeral: %w", vdi.ErrAccountsPersistent)
			}
			golden.accounts = accounts
			if home != (vdi.HomeSettings{}) {
				if err := home.Validate(); err != nil {
					return err
				}
				if home.StorageClass == "" {
					// Not silently the default of the cluster: that can be one
					// without snapshots, and so without a backup.
					home.StorageClass = golden.storageClass
				}
				opts.Home, golden.homeDisk = &home, true
			}
			if golden.image != "" {
				if _, err := vdi.SettingsOf(ns, name); err != nil { // before the build too
					return err
				}
				from = vdi.GoldenName(name)
				if err := golden.build(from, ns); err != nil {
					return err
				}
			}
			opts.From = from
			fmt.Fprintf(os.Stderr, "cloning %q → %d pool members in ns/%s...\n", from, size, ns)
			p, err := vdi.CreatePool(opts)
			if err != nil {
				return err
			}
			store, err := registry.NewStore()
			if err != nil {
				return fmt.Errorf("pool %q created with %d members in ns/%s, but opening its registry failed (all members retained): %w", name, len(p.Members), ns, err)
			}
			// Registration is not a rollback boundary: all clones already exist.
			for i, m := range p.Members {
				if err := store.SetRef(types.InstanceRef{Backend: "kubevirt", Context: config.KubeContext(), Namespace: ns, Name: m.Name}, types.RegistryEntry{}); err != nil {
					return fmt.Errorf("pool %q created with %d members in ns/%s, but saving member %q failed (%d/%d entries saved; all members retained): %w", name, len(p.Members), ns, m.Name, i, len(p.Members), err)
				}
			}
			fmt.Printf("pool %q created: %d members\n", name, len(p.Members))
			for _, m := range p.Members {
				fmt.Printf("  %s\n", m.Name)
			}
			return nil
		},
	}
	c.Flags().StringVar(&from, "from", "", "Existing VM to clone as the pool template")
	golden.addFlags(c, "80Gi", "4G", 2, "")
	c.Flags().IntVar(&size, "size", 1, "Number of pool members")
	c.Flags().BoolVar(&ephemeral, "ephemeral", false, "Recreate each member from its template when its claim ends (default: keep the member's disks)")
	c.Flags().BoolVar(&accounts, "accounts", false, "Sign each person in by itself, with an account of their own and no password (needs --ephemeral)")
	c.Flags().StringVar(&home.Size, "home-size", "", "Give each person a home disk of this size, such as 20Gi (default: no home disks)")
	c.Flags().StringVar(&home.StorageClass, "home-storage-class", "", "With --home-size: StorageClass, one that every node can reach (default: that of --storage-class, or else of the cluster)")
	c.Flags().StringVar(&home.AccessMode, "home-access-mode", "", "With --home-size: ReadWriteOnce, ReadWriteOncePod or ReadWriteMany (default: ReadWriteOnce)")
	c.Flags().StringArrayVar(&allow, "allow", nil, "Who may use the pool: a login or group:NAME; give it once for each")
	c.Flags().BoolVar(&everybody, "everybody", false, "Open the pool to everybody who signs in")
	c.MarkFlagsOneRequired("allow", "everybody")
	c.MarkFlagsMutuallyExclusive("allow", "everybody")
	c.MarkFlagsOneRequired("from", "image")
	c.MarkFlagsMutuallyExclusive("from", "image")
	return c
}

func poolListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List pools and their members",
		RunE: func(_ *cobra.Command, _ []string) error {
			pools, err := vdi.ListPools()
			if err != nil {
				return err
			}
			pools, err = withEmptyPools(pools)
			if err != nil {
				// The members are true all the same. What a pool allows is
				// not on this list.
				fmt.Fprintln(os.Stderr, "warning:", err)
			}
			if len(pools) == 0 {
				fmt.Println("No pools found.")
				return nil
			}
			for _, p := range pools {
				fmt.Printf("%s  (ns/%s, %d members)\n", p.Name, p.Namespace, len(p.Members))
				for _, m := range p.Members {
					status := "free"
					if m.AssignedTo != "" {
						status = "assigned to " + m.AssignedTo
					}
					running := "stopped"
					if m.Running {
						running = "running"
					}
					fmt.Printf("  %-24s %-24s %s\n", m.Name, status, running)
				}
			}
			return nil
		},
	}
}

func poolDeleteCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "delete <name>",
		Short: "Delete a pool and all its members (home disks stay)",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			return vdi.DeletePool(nsOrDefault(), args[0])
		},
	}
}

func assignCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "assign <pool> <user>",
		Short: "Claim the first free member of a pool for a user (starts it if stopped)",
		Args:  cobra.ExactArgs(2),
		RunE: func(_ *cobra.Command, args []string) error {
			member, err := vdi.Assign(nsOrDefault(), args[0], args[1])
			if err != nil {
				return err
			}
			fmt.Printf("assigned %s → %s\n", member, args[1])
			fmt.Printf("connect:  corral vdi connect %s\n", member)
			return nil
		},
	}
}

func unassignCmd() *cobra.Command {
	var wipe bool
	c := &cobra.Command{
		Use:   "unassign <member>",
		Short: "Release a member back to its pool's free set and stop it",
		Long: `Release a member back to its pool's free set and stop it.

A persistent desktop keeps its disks. The next person gets it with the files that
are on them. --wipe deletes these disks and makes the desktop again from the
template of the pool. A home disk stays. An ephemeral desktop is always made again.`,
		Args: cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			if wipe {
				return vdi.Wipe(nsOrDefault(), args[0])
			}
			return vdi.Unassign(nsOrDefault(), args[0])
		},
	}
	c.Flags().BoolVar(&wipe, "wipe", false, "Delete the files on a persistent desktop and make it again from its template")
	return c
}

func usbCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "usb",
		Short: "`corral usb` for assigned desktops",
	}
	cmd.AddCommand(usbListCmd(), usbRedirCmd())
	return cmd
}

// Seams for tests. Both are what `corral usb` uses too.
var (
	usbDevices = qemu.USBDevices
	attachUSB  = usbattach.Attach
)

func usbListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List local USB devices (the same as `corral usb list`)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			devs, err := usbDevices()
			if err != nil {
				return err
			}
			return usbattach.WriteList(cmd.OutOrStdout(), devs)
		},
	}
}

func usbRedirCmd() *cobra.Command {
	var (
		deviceID string
		user     string
	)
	c := &cobra.Command{
		Use:   "redir <member>",
		Short: "`corral usb attach` for an assigned desktop",
		Long: `Give a USB device of this computer to an assigned desktop until you press
Ctrl+C. This is "corral usb attach", after a check that the desktop is assigned
(with --user, to that person) and that it runs.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			member := args[0]
			ns := nsOrDefault()

			// Check backend context support
			var kubeContext string
			if contextName != "" {
				cfg, ok := config.FindContext(contextName)
				if !ok {
					return fmt.Errorf("unknown context %q (see corral context ls)", contextName)
				}
				if cfg.Backend != "kubevirt" {
					return fmt.Errorf("USB redirection is only supported on the kubevirt backend (context %q is %s)", contextName, cfg.Backend)
				}
				kubeContext = cfg.Context
			} else {
				def := config.DefaultContext()
				if def.Backend == "kubevirt" {
					kubeContext = def.Context
				}
			}

			// Validate member assignment, running state, and authorization
			m, err := vdi.ValidateUSBRedir(vdi.USBRedirOpts{
				Namespace: ns,
				Member:    member,
				User:      user,
				Context:   kubeContext,
			})
			if err != nil {
				return err
			}

			// Device selection
			var id qemu.USBID
			if deviceID != "" {
				if id, err = qemu.ParseUSBID(deviceID); err != nil {
					return err
				}
			}
			devs, err := usbDevices()
			if err != nil {
				return err
			}
			if deviceID == "" {
				if len(devs) == 0 {
					return fmt.Errorf("no USB devices are plugged in")
				}
				if len(devs) > 1 {
					return fmt.Errorf("multiple USB devices available; specify --device <vendor:product> (see `corral usb list`)")
				}
				id = devs[0].USBID
			}
			i := slices.IndexFunc(devs, func(d qemu.USBDevice) bool { return d.String() == id.String() })
			if i < 0 {
				return fmt.Errorf("USB device %q not found on local host (see `corral usb list`)", deviceID)
			}
			dev := devs[i]

			// Says `corral usb on` when the VM has no ports, before asking.
			dial, err := usbattach.Cluster(kubevirt.InContext(kubeContext), ns, member)
			if err != nil {
				return err
			}

			// Surface security, exclusivity, disconnect, and migration implications
			fmt.Fprintf(os.Stderr, "\nAbout to redirect USB device %s (%s) to %s (assigned to %s):\n",
				dev, dev.Name, member, m.AssignedTo)
			for _, consequence := range vdi.USBConsequences() {
				fmt.Fprintf(os.Stderr, "  • %s\n", consequence)
			}

			if !assumeYes {
				fmt.Fprint(os.Stderr, "\nProceed with USB redirection? [y/N] ")
				var answer string
				fmt.Scanln(&answer)
				if strings.ToLower(strings.TrimSpace(answer)) != "y" {
					return fmt.Errorf("cancelled")
				}
			}

			parent := cmd.Context()
			if parent == nil {
				parent = context.Background()
			}
			ctx, stop := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
			defer stop()
			return attachUSB(ctx, os.Stderr, member, dev.USBID, dial)
		},
	}
	c.Flags().StringVarP(&deviceID, "device", "d", "", "USB device, as vendor:product")
	c.Flags().StringVarP(&user, "user", "u", "", "Expected assignment owner for authorization check")
	c.Flags().BoolVarP(&assumeYes, "yes", "y", false, "Skip confirmation prompt")
	return c
}

func main() {
	if sdk.HandleMetadata(sdk.Metadata{
		Name:        "vdi",
		Version:     "0.3.0",
		Description: "Desktop pools, CT-backed ephemeral desktop pools, and native USB redirection",
		Capabilities: []string{
			"cli-command",
			"vdi-pools",
			"vdi-ct-pools",
			"usb-redirection",
		},
		Permissions: []string{
			"execute kubectl and virtctl",
			"enumerate local USB devices",
			"redirect local host USB devices to guest VMs",
			"mutate KubeVirt VMs and labels",
			"manage ConfigMaps with the settings of VM pools",
			"manage CT pods, PVCs, ConfigMaps, and Leases for CT pools",
		},
		SupportedBackends: []string{"kubevirt"},
	}) {
		return
	}
	if err := rootCmd().Execute(); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

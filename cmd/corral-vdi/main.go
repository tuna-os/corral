// corral-vdi is the VDI Corral plugin: Phase 1 of RFC-0001
// (docs/rfc/0001-vdi-plugin.md) — static desktop pools with manual
// assignment, built by cloning an already-built "golden" VM N times
// (kubevirt.Client.Clone) and tracking assignment as plain labels on the
// VM object, not a new CRD. Installed via the marketplace
// (`corral plugin install vdi`) and invoked as `corral vdi`.
package main

import (
	"fmt"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"github.com/tuna-os/corral/pkg/backend"
	"github.com/tuna-os/corral/pkg/config"
	"github.com/tuna-os/corral/pkg/kubevirt"
	"github.com/tuna-os/corral/pkg/plugin/sdk"
	"github.com/tuna-os/corral/pkg/registry"
	"github.com/tuna-os/corral/pkg/types"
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
	root.AddCommand(poolCmd(), assignCmd(), unassignCmd(), connectCmd(), usbCmd(), ctPoolCmd())
	return root
}

func poolCmd() *cobra.Command {
	pool := &cobra.Command{
		Use:   "pool",
		Short: "Manage desktop pools",
	}
	pool.AddCommand(poolCreateCmd(), poolListCmd(), poolUpdateCmd(), poolDeleteCmd())
	return pool
}

func poolCreateCmd() *cobra.Command {
	var from string
	var size int
	var ephemeral bool
	var homeSize string
	var golden goldenImage
	c := &cobra.Command{
		Use:   "create <name>",
		Short: "Create a pool from an existing VM or a bootc image",
		Long: `Create a pool of <size> clones.

--from clones a VM that you made. Clones of a VM that has run share its machine
ID and its SSH host keys.

--image builds a VM named <name>-golden from a bootc image and clones that. It
never runs, so each member gets its own identity. Keep it: --ephemeral makes
members again from it. This needs the bootc plugin.`,
		Args: cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			name := args[0]
			ns := nsOrDefault()
			if size < 1 {
				return fmt.Errorf("--size must be >= 1") // before a build that takes minutes
			}
			if golden.image != "" {
				var err error
				if from, err = golden.build(goldenName(name), ns); err != nil {
					return err
				}
			}
			fmt.Fprintf(os.Stderr, "cloning %q → %d pool members in ns/%s...\n", from, size, ns)
			p, err := vdi.CreatePool(vdi.CreateOpts{Name: name, Namespace: ns, From: from, Size: size, Ephemeral: ephemeral, HomeSize: homeSize})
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
	golden.flags(c, "Bootc image to build the pool template from: a catalog name or an OCI ref")
	c.Flags().IntVar(&size, "size", 1, "Number of pool members")
	c.Flags().BoolVar(&ephemeral, "ephemeral", false, "Recreate each member from its template when its claim ends (default: keep the member's disks)")
	c.Flags().StringVar(&homeSize, "home-size", "", "Preview: give each person a home disk of this size (such as 20Gi) that follows them between members")
	c.MarkFlagsOneRequired("from", "image")
	c.MarkFlagsMutuallyExclusive("from", "image")
	return c
}

// flags adds the flags that describe a golden VM built from a bootc image.
func (g *goldenImage) flags(c *cobra.Command, imageUsage string) {
	c.Flags().StringVar(&g.image, "image", "", imageUsage)
	c.Flags().StringVar(&g.disk, "disk", "80Gi", "With --image: disk size")
	c.Flags().StringVar(&g.mem, "mem", "4G", "With --image: memory")
	c.Flags().IntVar(&g.cpu, "cpu", 2, "With --image: vCPUs")
	c.Flags().StringVar(&g.storageClass, "storage-class", "", "With --image: StorageClass for the disk (default: cluster preference)")
	c.Flags().StringVar(&g.sshKey, "ssh-key", "", "With --image: SSH public key (default: ~/.ssh/*.pub)")
}

func poolUpdateCmd() *cobra.Command {
	var golden goldenImage
	c := &cobra.Command{
		Use:   "update <name> --image <image>",
		Short: "Change the image of an ephemeral pool",
		Long: `Build a new template VM named <name>-golden-<n> beside the old one. When the
build succeeds, every free member is made again from it at once. Claimed members
are not touched: they change at their next release. The command fails, and names
the member, when a free member keeps the old image.

The template takes its disk, memory and vCPUs from the flags, not from the old
template. A persistent pool cannot be updated.`,
		Args: cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			name, ns := args[0], nsOrDefault()
			if err := vdi.CheckRepoint(ns, name); err != nil {
				return err // before a build that takes minutes
			}
			from, err := golden.build(nextGoldenName(name, ns), ns)
			if err != nil {
				return err
			}
			if err := vdi.RepointPool(ns, name, from); err != nil {
				return fmt.Errorf("built %s, but updating pool %q did not finish (run the update again): %w", from, name, err)
			}
			fmt.Printf("pool %q now uses %s\n", name, from)
			return nil
		},
	}
	golden.flags(c, "Bootc image of the new template: a catalog name or an OCI ref")
	c.MarkFlagsOneRequired("image")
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
		Short: "Delete a pool and all its members",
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
	return &cobra.Command{
		Use:   "unassign <member>",
		Short: "Release a member back to its pool's free set and stop it",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			return vdi.Unassign(nsOrDefault(), args[0])
		},
	}
}

func usbCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "usb",
		Short: "Manage USB device redirection for assigned desktops",
	}
	cmd.AddCommand(usbListCmd(), usbRedirCmd())
	return cmd
}

func usbListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List local USB devices available for redirection",
		RunE: func(_ *cobra.Command, _ []string) error {
			devs, err := vdi.ListLocalUSBDevices()
			if err != nil {
				return err
			}
			if len(devs) == 0 {
				fmt.Println("No USB devices found on local host.")
				return nil
			}
			w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
			fmt.Fprintln(w, "SELECTOR\tBUS.DEV\tSTATUS\tDESCRIPTION")
			for _, d := range devs {
				status := "available"
				if d.Busy {
					status = "busy (" + d.BusyReason + ")"
				}
				busDev := fmt.Sprintf("%s.%s", d.BusNum, d.DevNum)
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", d.Selector(), busDev, status, d.Description)
			}
			return w.Flush()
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
		Short: "Redirect a local USB device to an authorized assigned desktop",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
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
				Device:    deviceID,
				User:      user,
				Context:   kubeContext,
			})
			if err != nil {
				return err
			}

			// Device enumeration & selection
			devs, err := vdi.ListLocalUSBDevices()
			if err != nil {
				return err
			}

			var selectedDev *vdi.USBDevice
			if deviceID != "" {
				for _, d := range devs {
					if d.Selector() == deviceID || fmt.Sprintf("%s:%s", d.VendorID, d.ProductID) == deviceID || fmt.Sprintf("%s.%s", d.BusNum, d.DevNum) == deviceID {
						selectedDev = &d
						break
					}
				}
				if selectedDev == nil {
					return fmt.Errorf("USB device %q not found on local host (see `corral vdi usb list`)", deviceID)
				}
			} else {
				// Interactive / first available or require --device
				var avail []vdi.USBDevice
				for _, d := range devs {
					if !d.Busy {
						avail = append(avail, d)
					}
				}
				if len(avail) == 0 {
					return fmt.Errorf("no available USB devices found on local host")
				}
				if len(avail) == 1 {
					selectedDev = &avail[0]
				} else {
					return fmt.Errorf("multiple USB devices available; specify --device <selector> (see `corral vdi usb list`)")
				}
			}

			if selectedDev.Busy {
				return fmt.Errorf("device %s (%s) is busy: %s", selectedDev.Selector(), selectedDev.Description, selectedDev.BusyReason)
			}

			// Surface security, exclusivity, disconnect, and migration implications
			fmt.Fprintf(os.Stderr, "\nAbout to redirect USB device %s (%s) to %s (assigned to %s):\n",
				selectedDev.Selector(), selectedDev.Description, member, m.AssignedTo)
			for _, consequence := range vdi.USBConsequences(*selectedDev) {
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

			client := kubevirt.NewClient(ns)
			client.Context = kubeContext
			virtctlPath, err := client.Virtctl()
			if err != nil {
				return err
			}

			cmd := vdi.BuildVirtctlUSBCmd(virtctlPath, member, ns, selectedDev.Selector(), kubeContext)
			cmd.Stdin = os.Stdin
			cmd.Stdout = os.Stdout
			cmd.Stderr = os.Stderr

			fmt.Fprintf(os.Stderr, "Starting native USB redirection for %s -> %s... (Press Ctrl+C to disconnect)\n", selectedDev.Selector(), member)
			if err := cmd.Run(); err != nil {
				return fmt.Errorf("USB redirection transport error: %w", err)
			}
			return nil
		},
	}
	c.Flags().StringVarP(&deviceID, "device", "d", "", "USB device selector (vendorId:productId or bus.dev)")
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

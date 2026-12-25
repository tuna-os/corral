package cmd

import (
	"log/slog"
	"os"

	"github.com/spf13/cobra"

	"github.com/tuna-os/corral/pkg/ippshare"
	"github.com/tuna-os/corral/pkg/qemu"
)

// ippForwardCmd is what QEMU starts for each connection of a guest to the
// printers of this computer. See the printers setting in pkg/qemu.
var ippForwardCmd = &cobra.Command{
	Use:    qemu.PrintForwarder + " <jobs-folder>",
	Short:  "Pass one connection of a guest to the printers of this computer",
	Hidden: true,
	Args:   cobra.ExactArgs(1),
	// The standard streams are all the guest's connection, and QEMU also points
	// the error stream there. So nothing here may log.
	PersistentPreRunE: func(*cobra.Command, []string) error {
		slog.SetDefault(slog.New(slog.DiscardHandler))
		return nil
	},
	RunE: func(_ *cobra.Command, args []string) error {
		queues := ippshare.Queues("ipp://localhost:631", "/run/cups/cups.sock", qemu.PrintAddress, args[0])
		return ippshare.ServeStream(os.Stdin, os.Stdout, queues)
	},
}

func init() { rootCmd.AddCommand(ippForwardCmd) }

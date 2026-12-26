package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"

	"github.com/spf13/cobra"

	"github.com/tuna-os/corral/pkg/davshare"
	"github.com/tuna-os/corral/pkg/ippshare"
	"github.com/tuna-os/corral/pkg/kubevirt"
	"github.com/tuna-os/corral/pkg/logging"
	"github.com/tuna-os/corral/pkg/relay"
)

var shareWrite bool

var displayShareCmd = &cobra.Command{
	Use:   "share <name> <folder>",
	Short: "Share a folder of this computer with a running VM until you press Ctrl+C",
	Long: `Share a folder of this computer with a running VM until you press Ctrl+C. The
folder stays on this computer, and the guest reads it over the network that the
console uses. The guest cannot change it without --write.

Everyone who is signed in to the guest can open the folder. A VM takes one
folder or printer at a time. Somebody has to allow it first: corral display on --folder.

The guest needs spice-webdavd. The folder is then at http://localhost:9843:

  Files in GNOME    Other Locations, dav://localhost:9843
  Dolphin in KDE    webdav://localhost:9843
  Windows           net use * http://localhost:9843/`,
	Example: `  corral display share desk ~/Documents/report
  corral display share lab/desk ./shared --write   # a VM of the peer "lab"`,
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		folder, err := davshare.Open(args[1], shareWrite)
		if err != nil {
			return err
		}
		defer logging.Close(folder)
		name, dial, err := shareDialer(args[0], "folder", kubevirt.Kube.DialFolder)
		if err != nil {
			return err
		}
		ctx, stop := signalContext(cmd.Context())
		defer stop()
		conn, err := dial(ctx)
		if err != nil {
			return err
		}
		can := "read"
		if shareWrite {
			can = "read and change"
		}
		fmt.Fprintf(os.Stderr, "%s can %s %s, at http://localhost:9843 in the guest. Press Ctrl+C to end.\n", name, can, args[1])
		return shareEnd(folder.Serve(ctx, conn))
	},
}

func shareEnd(err error) error {
	if errors.Is(err, io.EOF) {
		return errors.New("the VM closed the connection")
	}
	return err
}

var displayPrintCmd = &cobra.Command{
	Use:   "printer <name> <ipp-address>",
	Short: "Give a running VM a printer of this computer until you press Ctrl+C",
	Long: `Give a running VM a printer that this computer can reach, until you press
Ctrl+C. The guest prints without a driver. It sees this one printer and its own
jobs, not your other printers and not the jobs of other people.

Everyone who is signed in to the guest can print. A VM takes one folder or
printer at a time. Somebody has to allow it first: corral display on --printer.

A queue of CUPS on this computer is ipp://localhost/printers/NAME; lpstat -p lists
the names.

A Corral bootc desktop of a local VM adds this computer's default printer by
itself and removes it when it goes away, if its image has python3 and CUPS.
Other local Linux guests add the printer by hand. A local Windows guest adds
this computer's default printer by itself after you copy corral-printer.ps1 into
the guest and run it with -Local as administrator:

  powershell -ExecutionPolicy Bypass -File corral-printer.ps1 -Local

On KubeVirt, a Linux desktop built with corral bootc create --session-disk adds
the printer through spice-webdavd by itself.

Another guest needs spice-webdavd. A Windows guest then adds the printer by
itself and removes it afterwards, once you have run this in it, as
administrator, with the script pkg/ippshare/windows/corral-printer.ps1 of
Corral's source (-Uninstall removes it):

  powershell -ExecutionPolicy Bypass -File corral-printer.ps1

Windows names that printer after the shared one, not corral. A test in CI does
this with Windows Server 2022 in plain QEMU.

On a local VM, other Linux guests add the default printer by hand:

  Linux    lpadmin -p corral -E -v ipp://10.0.2.100:631/ipp/print -m everywhere

On KubeVirt, another Linux guest adds the printer by hand at
ipp://localhost:9843/ipp/print. Windows wants -Name for a manual setup, but may
give the printer the name of the shared one. The Windows script above can add
and remove it automatically. A local Windows guest can add a named queue by
address:

  Add-Printer -Name office -IppURL http://10.0.2.100:631/printers/office

The script with -Local adds the default printer; use the by-address command for
other local queues.`,
	Example: `  corral display printer desk ipp://localhost/printers/office
  corral display printer lab/desk ipp://192.168.1.9/ipp/print   # a VM of the peer "lab"`,
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		printer, err := ippshare.Open(args[1])
		if err != nil {
			return err
		}
		name, dial, err := shareDialer(args[0], "printer", kubevirt.Kube.DialPrinter)
		if err != nil {
			return err
		}
		ctx, stop := signalContext(cmd.Context())
		defer stop()
		conn, err := dial(ctx)
		if err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "%s can print on %s, at ipp://localhost:9843%s in the guest. Press Ctrl+C to end.\n", name, args[1], ippshare.Path)
		return shareEnd(davshare.ServeHandler(ctx, conn, printer))
	},
}

// shareDialer returns how to reach a VM's port for a folder or a printer: on its
// cluster, or through a peer Corral for "peer/name".
func shareDialer(target, kind string, direct func(k kubevirt.Kube, ctx context.Context, namespace, name string) (net.Conn, error)) (name string, dial func(context.Context) (net.Conn, error), err error) {
	if t, isPeer, err := resolvePeerTarget(target); isPeer {
		if err != nil {
			return "", nil, err
		}
		path := relay.Path(kind, t.vm.Namespace, t.vm.Name, t.vm.Context)
		return t.vm.Name, func(ctx context.Context) (net.Conn, error) {
			return relay.Dial(ctx, t.peer.URL, t.peer.Token, path, "it is too old to share a "+kind+", or you may not open this VM's console")
		}, nil
	}
	vm, kube, err := displayVM(target)
	if err != nil {
		return "", nil, err
	}
	if err := allowedByPool(poolRules(vm, kube), []string{kind}); err != nil {
		return "", nil, err
	}
	return vm.Name, func(ctx context.Context) (net.Conn, error) { return direct(kube, ctx, vm.Namespace, vm.Name) }, nil
}

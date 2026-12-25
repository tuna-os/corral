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
folder at a time. Somebody has to allow it first: corral display on --folder.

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
		name, dial, err := folderDialer(args[0])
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
		if err := folder.Serve(ctx, conn); err != nil && !errors.Is(err, io.EOF) {
			return err
		} else if err != nil {
			return errors.New("the VM closed the connection")
		}
		return nil
	},
}

// folderDialer returns how to reach a VM's port for a folder: on its cluster,
// or through a peer Corral for "peer/name".
func folderDialer(target string) (name string, dial func(context.Context) (net.Conn, error), err error) {
	if t, isPeer, err := resolvePeerTarget(target); isPeer {
		if err != nil {
			return "", nil, err
		}
		path := relay.Path("folder", t.vm.Namespace, t.vm.Name, t.vm.Context)
		return t.vm.Name, func(ctx context.Context) (net.Conn, error) {
			return relay.Dial(ctx, t.peer.URL, t.peer.Token, path, "it is too old for shared folders, or you may not open this VM's console")
		}, nil
	}
	vm, kube, err := displayVM(target)
	if err != nil {
		return "", nil, err
	}
	return vm.Name, func(ctx context.Context) (net.Conn, error) { return kube.DialFolder(ctx, vm.Namespace, vm.Name) }, nil
}

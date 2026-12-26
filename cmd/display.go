package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/tuna-os/corral/pkg/kubevirt"
	"github.com/tuna-os/corral/pkg/logging"
	"github.com/tuna-os/corral/pkg/types"
	"github.com/tuna-os/corral/pkg/vdi"
)

var (
	displayImage     string
	displayClipboard bool
	displayFiles     bool
	displayFolder    bool
	displayPrinter   bool
	displayMonitor2  bool
	displayMonitor   int
)

var displayCmd = &cobra.Command{
	Use:   "display",
	Short: "Show a KubeVirt VM over RDP from outside the guest (experimental)",
	Long: `Give a KubeVirt VM Corral's integrated display. A container beside the VM takes
the screen, sound and clipboard from QEMU and speaks RDP. The guest needs no
network and no RDP server, and Corral shows the VM from its first screen on.

This is an experiment. The cluster needs the "Sidecar" feature gate and a
virt-launcher with QEMU's D-Bus display. display/README.md has the steps.`,
}

// displayVM finds a VM and says when it is not on KubeVirt.
func displayVM(name string) (types.VM, kubevirt.Kube, error) {
	vm, err := resolveVM(name)
	if err != nil {
		return vm, kubevirt.Kube{}, err
	}
	if vm.Backend != "" && vm.Backend != "kubevirt" {
		return vm, kubevirt.Kube{}, fmt.Errorf("%s is on %s; the integrated display is for KubeVirt", vm.Name, vm.Backend)
	}
	return vm, kubevirt.InContext(vm.Context), nil
}

// poolRules reads what the desktop pool of a VM turns off. They are for people
// who come through Corral: who may change the VM in the cluster can go around.
func poolRules(vm types.VM, kube kubevirt.Kube) vdi.Rules {
	return vdi.RulesOf(kube.Runner(), vm.Namespace, vm.Name, nil)
}

// allowedByPool refuses the switches that the pool of a VM turns off. The names
// are those of the flags of displayOnCmd.
func allowedByPool(rules vdi.Rules, allow []string) error {
	for _, what := range allow {
		rule := what
		switch what {
		case kubevirt.AllowFolder:
			rule = vdi.RuleFolders
		case kubevirt.AllowPrinter:
			rule = vdi.RulePrinters
		case kubevirt.AllowMonitor:
			continue // A screen is nothing that a pool turns off.
		}
		if err := rules.Err(rule); err != nil {
			return err
		}
	}
	return nil
}

func setDisplay(vm types.VM, kube kubevirt.Kube, image string, allow ...string) error {
	if err := kube.SetDisplay(vm.Namespace, vm.Name, image, allow...); err != nil {
		return err
	}
	state := "on"
	if image == "" {
		state = "off"
	}
	fmt.Fprintf(os.Stderr, "The integrated display of %s is %s.\n", vm.Name, state)
	if vm.Running {
		fmt.Fprintf(os.Stderr, "Restart the VM to use the change: corral restart %s\n", vm.Name)
	}
	return nil
}

var displayOnCmd = &cobra.Command{
	Use:   "on <name>",
	Short: "Add the integrated display to a VM",
	Long: `Add the integrated display to a VM. It gives the picture, sound, keyboard and
mouse to everyone who may open the VM's console. The clipboard, files, a
shared folder and a printer reach further into the guest, so each has its own
switch and is off without it. A second monitor is a switch too, and
"corral display listen NAME --monitor 2" opens it. The first two need the guest agent: spice-vdagent on
Linux, the SPICE guest tools on Windows. The others need spice-webdavd in the guest.

The image is the one that Corral publishes for the KubeVirt of the cluster, or
--image. The cluster also needs a virt-launcher with QEMU's D-Bus display.

Running the command again replaces the image and the switches.`,
	Example: `  corral display on desk
  corral display on desk --clipboard --files`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		var allow []string
		if displayClipboard {
			allow = append(allow, kubevirt.AllowClipboard)
		}
		if displayFiles {
			allow = append(allow, kubevirt.AllowFiles)
		}
		if displayFolder {
			allow = append(allow, kubevirt.AllowFolder)
		}
		if displayPrinter {
			allow = append(allow, kubevirt.AllowPrinter)
		}
		if displayMonitor2 {
			allow = append(allow, kubevirt.AllowMonitor)
		}
		vm, kube, err := displayVM(args[0])
		if err != nil {
			return err
		}
		if err := allowedByPool(poolRules(vm, kube), allow); err != nil {
			return err
		}
		image := displayImage
		if image == "" {
			if image, err = kube.PublishedDisplay(); err != nil {
				return err
			}
		}
		unknown, err := kube.CheckLauncher()
		if err != nil {
			return err
		}
		if unknown != nil {
			fmt.Fprintln(os.Stderr, "Corral cannot check that the virt-launcher has the D-Bus display:", unknown)
		}
		return setDisplay(vm, kube, image, allow...)
	},
}

var displayOffCmd = &cobra.Command{
	Use:   "off <name>",
	Short: "Take the integrated display out of a VM",
	Args:  cobra.ExactArgs(1),
	RunE: func(_ *cobra.Command, args []string) error {
		vm, kube, err := displayVM(args[0])
		if err != nil {
			return err
		}
		return setDisplay(vm, kube, "")
	},
}

var displayStatusCmd = &cobra.Command{
	Use:   "status <name>",
	Short: "Say whether a running VM has the integrated display",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		vm, kube, err := displayVM(args[0])
		if err != nil {
			return err
		}
		d, ok := kube.FindDisplay(vm.Namespace, vm.Name)
		if jsonOutput {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{
				"vm": vm.Name, "namespace": vm.Namespace, "display": ok, "pod": d.Pod, "container": d.Container,
				"clipboard": d.Allowed(kubevirt.AllowClipboard), "files": d.Allowed(kubevirt.AllowFiles),
				"folder": d.Allowed(kubevirt.AllowFolder), "printer": d.Allowed(kubevirt.AllowPrinter),
				"monitor": d.Allowed(kubevirt.AllowMonitor),
			})
		}
		if !ok {
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s does not run with the integrated display.\n", vm.Name)
			return err
		}
		allowed := "Clipboard, files, a shared folder and a printer are off."
		if d.Allows != "" {
			allowed = "Allowed: " + strings.ReplaceAll(d.Allows, ",", ", ") + "."
		}
		_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s runs with the integrated display (%s in pod %s). %s\n", vm.Name, d.Container, d.Pod, allowed)
		return err
	},
}

var displaySendCmd = &cobra.Command{
	Use:   "send <name> <file>...",
	Short: "Put files into the guest, normally into its Downloads folder",
	Args:  cobra.MinimumNArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		vm, kube, err := displayVM(args[0])
		if err != nil {
			return err
		}
		if err := poolRules(vm, kube).Err(vdi.RuleFiles); err != nil {
			return err
		}
		ctx, stop := signalContext(cmd.Context())
		defer stop()
		for _, path := range args[1:] {
			if err := sendFile(ctx, kube, vm, path); err != nil {
				return fmt.Errorf("%s: %w", path, err)
			}
			fmt.Fprintf(os.Stderr, "%s has %s.\n", vm.Name, filepath.Base(path))
		}
		return nil
	},
}

func sendFile(ctx context.Context, kube kubevirt.Kube, vm types.VM, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer logging.Close(f)
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("only a normal file can go into the guest")
	}
	return kube.SendFile(ctx, vm.Namespace, vm.Name, filepath.Base(path), info.Size(), f)
}

var displayAddr string

var displayListenCmd = &cobra.Command{
	Use:   "listen <name>",
	Short: "Open a VM's display on a local port for any RDP client",
	Long: `Open a local port that leads to a VM's RDP, so that Remmina, FreeRDP or Windows
can show it. The port is for this computer only, and every program on this
computer can use it while the command runs.

--monitor 2 opens the second monitor of a VM that was turned on with
--second-monitor, as a connection of its own. Sound, the clipboard and files
stay with the first.`,
	Example: `  corral display listen desk
  corral display listen desk --monitor 2 --addr 127.0.0.1:3391`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if displayMonitor != 1 && displayMonitor != 2 {
			return fmt.Errorf("a VM has monitor 1 and 2, not %d", displayMonitor)
		}
		vm, kube, err := displayVM(args[0])
		if err != nil {
			return err
		}
		if displayMonitor == 2 {
			if err := kube.CheckSecondMonitor(vm.Namespace, vm.Name); err != nil {
				return err
			}
		}
		ruled := poolRules(vm, kube).Any()
		l, err := listenLoopback(displayAddr)
		if err != nil {
			return err
		}
		ctx, stop := signalContext(cmd.Context())
		defer stop()
		fmt.Fprintf(os.Stderr, "RDP of %s is on %s. Press Ctrl+C to end.\n", vm.Name, l.Addr())
		dialer := kubevirt.RealConsoleDialer{Context: vm.Context}
		return forward(ctx, l, func() (net.Conn, error) {
			if displayMonitor == 2 {
				return kube.DialSecondMonitor(vm.Namespace, vm.Name)
			}
			if ruled { // not to a server in the guest
				return dialer.DialDisplay(vm.Namespace, vm.Name)
			}
			return dialer.Dial(vm.Namespace, vm.Name, kubevirt.RDP)
		})
	},
}

// listenLoopback listens on an address of this computer only.
func listenLoopback(addr string) (net.Listener, error) {
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	if tcp, ok := l.Addr().(*net.TCPAddr); !ok || !tcp.IP.IsLoopback() {
		return nil, errors.Join(fmt.Errorf("%s is not an address of this computer only, and the port has no sign-in", addr), l.Close())
	}
	return l, nil
}

// forward joins each connection to l with one that dial opens, until ctx ends.
func forward(ctx context.Context, l net.Listener, dial func() (net.Conn, error)) error {
	stop := context.AfterFunc(ctx, func() { logging.Close(l) })
	defer stop()
	for {
		client, err := l.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		go func() {
			defer logging.Close(client)
			vm, err := dial()
			if err != nil {
				fmt.Fprintln(os.Stderr, "The VM does not answer:", err)
				return
			}
			end := context.AfterFunc(ctx, func() { logging.Close(client) })
			defer end()
			go func() {
				if _, err := io.Copy(vm, client); err != nil {
					slog.Debug("the RDP client left", "error", err)
				}
				logging.Close(vm)
			}()
			if _, err := io.Copy(client, vm); err != nil && !errors.Is(err, net.ErrClosed) && !errors.Is(err, io.ErrClosedPipe) {
				fmt.Fprintln(os.Stderr, err)
			}
			logging.Close(vm)
		}()
	}
}

func init() {
	displayListenCmd.Flags().StringVar(&displayAddr, "addr", "127.0.0.1:3390", "Address on this computer")
	displayListenCmd.Flags().IntVar(&displayMonitor, "monitor", 1, "Which monitor of the VM: 1 or 2")
	displayOnCmd.Flags().BoolVar(&displayMonitor2, "second-monitor", false, "Give the VM a second monitor")
	displayOnCmd.Flags().StringVar(&displayImage, "image", "", "Image of the display container")
	displayOnCmd.Flags().BoolVar(&displayClipboard, "clipboard", false, "Share the clipboard with the guest: text and pictures")
	displayOnCmd.Flags().BoolVar(&displayFiles, "files", false, "Let who may open the console put files into the guest")
	displayOnCmd.Flags().BoolVar(&displayFolder, "folder", false, "Let who may open the console share a folder with the guest")
	displayOnCmd.Flags().BoolVar(&displayPrinter, "printer", false, "Let who may open the console give the guest a printer")
	displayShareCmd.Flags().BoolVar(&shareWrite, "write", false, "Let the guest change the folder")
	displayCmd.AddCommand(displayOnCmd, displayOffCmd, displayStatusCmd, displayListenCmd, displaySendCmd, displayShareCmd, displayPrintCmd)
	rootCmd.AddCommand(displayCmd)
}

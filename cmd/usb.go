package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"

	"github.com/spf13/cobra"

	"github.com/tuna-os/corral/pkg/kubevirt"
	"github.com/tuna-os/corral/pkg/qemu"
	"github.com/tuna-os/corral/pkg/relay"
	"github.com/tuna-os/corral/pkg/types"
	"github.com/tuna-os/corral/pkg/usbattach"
	"github.com/tuna-os/corral/pkg/vdi"
)

var usbCmd = &cobra.Command{
	Use:   "usb",
	Short: "Give a USB device of this computer to a KubeVirt VM",
	Long: `Give a USB device of this computer to a KubeVirt VM, such as a security key, a
memory stick or a serial adapter. The VM can be anywhere: the device goes over
the same connection as the console.

A VM needs USB ports for this. "corral usb on" adds them, and the VM gets them
when it starts again.`,
}

var usbListCmd = &cobra.Command{
	Use:   "list",
	Short: "List the USB devices of this computer",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		devices, err := qemu.USBDevices()
		if err != nil {
			return err
		}
		if jsonOutput {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(devices)
		}
		return usbattach.WriteList(cmd.OutOrStdout(), devices)
	},
}

// usbVM finds a VM and says when it is not on KubeVirt.
func usbVM(name string) (types.VM, kubevirt.Kube, error) {
	vm, err := resolveVM(name)
	if err != nil {
		return vm, kubevirt.Kube{}, err
	}
	if vm.Backend != "" && vm.Backend != "kubevirt" {
		return vm, kubevirt.Kube{}, fmt.Errorf("%s is on %s; `corral usb` is for KubeVirt VMs", vm.Name, vm.Backend)
	}
	return vm, kubevirt.InContext(vm.Context), nil
}

func setUSB(name string, on bool) error {
	vm, kube, err := usbVM(name)
	if err != nil {
		return err
	}
	if on {
		if err := poolRules(vm, kube).Err(vdi.RuleUSB); err != nil {
			return err
		}
	}
	if err := kube.SetUSB(vm.Namespace, vm.Name, on); err != nil {
		return err
	}
	state := "off"
	if on {
		state = "on"
	}
	fmt.Fprintf(os.Stderr, "USB ports of %s are %s.\n", vm.Name, state)
	if vm.Running {
		fmt.Fprintf(os.Stderr, "Restart the VM to use the change: corral restart %s\n", vm.Name)
	}
	return nil
}

var usbOnCmd = &cobra.Command{
	Use:   "on <name>",
	Short: "Give a VM ports for USB devices",
	Args:  cobra.ExactArgs(1),
	RunE:  func(_ *cobra.Command, args []string) error { return setUSB(args[0], true) },
}

var usbOffCmd = &cobra.Command{
	Use:   "off <name>",
	Short: "Take the ports for USB devices out of a VM",
	Args:  cobra.ExactArgs(1),
	RunE:  func(_ *cobra.Command, args []string) error { return setUSB(args[0], false) },
}

var usbStatusCmd = &cobra.Command{
	Use:   "status <name>",
	Short: "Say whether a VM can take USB devices",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		vm, kube, err := usbVM(args[0])
		if err != nil {
			return err
		}
		state, err := kube.USB(vm.Namespace, vm.Name)
		if err != nil {
			return err
		}
		if jsonOutput {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(state)
		}
		words := "can take USB devices now"
		if why := usbattach.NotReady(vm.Name, state); why != nil {
			words = "cannot take USB devices: " + why.Error()
		}
		_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s %s.\n", vm.Name, words)
		return err
	},
}

// usbDialer returns how to reach the USB ports of a VM: directly on its
// cluster, or through a peer Corral for "peer/name".
func usbDialer(target string) (name string, dial func(context.Context) (net.Conn, error), err error) {
	if t, isPeer, err := resolvePeerTarget(target); isPeer {
		if err != nil {
			return "", nil, err
		}
		path := relay.Path("usb", t.vm.Namespace, t.vm.Name, t.vm.Context)
		return t.vm.Name, func(ctx context.Context) (net.Conn, error) {
			return relay.Dial(ctx, t.peer.URL, t.peer.Token, path, "USB devices are off there, or you may not open this VM's console")
		}, nil
	}
	vm, kube, err := usbVM(target)
	if err != nil {
		return "", nil, err
	}
	if err := poolRules(vm, kube).Err(vdi.RuleUSB); err != nil {
		return "", nil, err
	}
	dial, err = usbattach.Cluster(kube, vm.Namespace, vm.Name)
	if err != nil {
		return "", nil, err
	}
	return vm.Name, dial, nil
}

var usbAttachCmd = &cobra.Command{
	Use:   "attach <name> <vendor:product>",
	Short: "Give a USB device to a running VM until you press Ctrl+C",
	Long: `Give a USB device of this computer to a running VM until you press Ctrl+C. This
computer cannot use the device then, and the guest has full control of it.

Linux only. Your account needs write access to the device, which a udev rule
can give. On other systems, use "corral usb listen" with the program
usbredirect.`,
	Example: `  corral usb list
  corral usb attach desk 1050:0407
  corral usb attach lab/desk 1050:0407   # a VM of the peer "lab"`,
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		id, err := qemu.ParseUSBID(args[1])
		if err != nil {
			return err
		}
		name, dial, err := usbDialer(args[0])
		if err != nil {
			return err
		}
		ctx, stop := signalContext(cmd.Context())
		defer stop()
		return usbattach.Attach(ctx, os.Stderr, name, id, dial)
	},
}

var usbAddr string

var usbListenCmd = &cobra.Command{
	Use:   "listen <name>",
	Short: "Open a VM's USB ports on a local port for the program usbredirect",
	Long: `Open a local port that leads to a VM's USB ports, for the program usbredirect.
Use it for what "corral usb attach" cannot do. The port is for this computer
only, and every program on this computer can use it while the command runs.`,
	Example: `  corral usb listen desk
  usbredirect --device 1050:0407 --to 127.0.0.1:4000`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		name, dial, err := usbDialer(args[0])
		if err != nil {
			return err
		}
		l, err := listenLoopback(usbAddr)
		if err != nil {
			return err
		}
		ctx, stop := signalContext(cmd.Context())
		defer stop()
		fmt.Fprintf(os.Stderr, "USB ports of %s are on %s. Press Ctrl+C to end.\n", name, l.Addr())
		return forward(ctx, l, func() (net.Conn, error) { return dial(ctx) })
	},
}

func init() {
	usbListenCmd.Flags().StringVar(&usbAddr, "addr", "127.0.0.1:4000", "Address on this computer")
	usbCmd.AddCommand(usbListCmd, usbOnCmd, usbOffCmd, usbStatusCmd, usbAttachCmd, usbListenCmd)
	rootCmd.AddCommand(usbCmd)
}

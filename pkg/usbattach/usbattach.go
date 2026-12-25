// Package usbattach is what `corral usb` and `corral vdi usb` share: the list
// of this computer's USB devices, and giving one of them to a KubeVirt VM.
package usbattach

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"text/tabwriter"

	"github.com/tuna-os/corral/pkg/kubevirt"
	"github.com/tuna-os/corral/pkg/qemu"
	"github.com/tuna-os/corral/pkg/usbredir"
)

// Dial reaches a free USB port of a VM.
type Dial func(context.Context) (net.Conn, error)

// WriteList writes the USB devices as a table.
func WriteList(out io.Writer, devices []qemu.USBDevice) error {
	if len(devices) == 0 {
		_, err := fmt.Fprintln(out, "No USB devices are plugged in.")
		return err
	}
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	if _, err := fmt.Fprintln(w, "DEVICE\tPORT\tNAME"); err != nil {
		return err
	}
	for _, d := range devices {
		if _, err := fmt.Fprintf(w, "%s\t%s\t%s\n", d, d.Port, d.Name); err != nil {
			return err
		}
	}
	return w.Flush()
}

// Cluster returns how to reach the USB ports of a VM on its cluster, or says
// what a person has to do first.
func Cluster(kube kubevirt.Kube, namespace, name string) (Dial, error) {
	state, err := kube.USB(namespace, name)
	if err != nil {
		return nil, err
	}
	if why := NotReady(name, state); why != nil {
		return nil, fmt.Errorf("%s cannot take USB devices: %w", name, why)
	}
	return func(context.Context) (net.Conn, error) { return kube.DialUSB(namespace, name) }, nil
}

// NotReady says what a person has to do first, or nothing.
func NotReady(name string, s kubevirt.USBState) error {
	switch {
	case s.Ready:
		return nil
	case !s.Enabled:
		return fmt.Errorf("it has no USB ports. Add them with `corral usb on %s`", name)
	case s.Running:
		return fmt.Errorf("it gets its USB ports when it starts again. Use `corral restart %s`", name)
	default:
		return errors.New("it is off")
	}
}

// Attach gives a USB device of this computer to the VM behind dial, until ctx
// ends, the VM closes the port or the device is unplugged. It says on status
// when the VM has the device.
func Attach(ctx context.Context, status io.Writer, name string, id qemu.USBID, dial func(context.Context) (net.Conn, error)) error {
	file, release, err := qemu.OpenUSB(id)
	if err != nil {
		return err
	}
	defer release()
	conn, err := dial(ctx)
	if err != nil {
		return errors.Join(err, file.Close())
	}
	dev, err := usbredir.Open(file)
	if err != nil {
		return errors.Join(err, file.Close(), conn.Close())
	}
	session, err := usbredir.Start(ctx, conn, dev)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(status, "%s has the USB device %s. Press Ctrl+C to take it back.\n", name, id); err != nil {
		// The device is with the VM all the same.
		slog.Debug("saying that the VM has the USB device", "error", err)
	}
	return session.Wait()
}

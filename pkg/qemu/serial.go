package qemu

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"time"
)

// serialConsoleEnabled reports whether a new VM gets a serial port that can be
// typed into, and not only a log of it (#929). It is a prototype: set
// CORRAL_QEMU_SERIAL=1 to have it.
func serialConsoleEnabled() bool { return os.Getenv("CORRAL_QEMU_SERIAL") == "1" }

func serialSocketPath(name string) string {
	return filepath.Join(VMHome(), name, "serial.sock")
}

// DialSerial connects to the serial port of a running VM. QEMU serves one
// connection at a time.
func DialSerial(name string) (net.Conn, error) {
	if err := CheckVMName(name); err != nil {
		return nil, err
	}
	meta, err := readMetadata(name)
	if err != nil {
		return nil, err
	}
	if !meta.SerialConsole {
		return nil, fmt.Errorf("VM %q has no serial console", name)
	}
	return net.DialTimeout("unix", serialSocketPath(name), 5*time.Second)
}

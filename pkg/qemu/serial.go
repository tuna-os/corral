package qemu

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

// serialConsoleEnabled reports whether a new VM gets a serial port that can be
// typed into, and not only a log of it (#929). CORRAL_QEMU_SERIAL=0 turns it
// off.
func serialConsoleEnabled() bool { return os.Getenv("CORRAL_QEMU_SERIAL") != "0" }

// serialSocketFits reports whether the VM's serial socket has a path that a
// Unix socket can have. The system's limit counts a closing zero byte.
func serialSocketFits(name string) bool {
	return len(serialSocketPath(name)) < len(syscall.RawSockaddrUnix{}.Path)
}

// logOnlySerial is a QEMU command whose serial port on socket is only a log.
func logOnlySerial(args []string, socket, log string) []string {
	out := slices.Clone(args)
	for i, a := range out {
		if strings.HasPrefix(a, "socket,id=serial0,path="+socket+",") {
			out[i] = serialLogChardev(log)
		}
	}
	return out
}

// serialLogChardev writes the guest's serial port to a file. It appends, so
// the log of an earlier boot stays.
func serialLogChardev(log string) string {
	return "file,id=serial0,path=" + log + ",append=on"
}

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

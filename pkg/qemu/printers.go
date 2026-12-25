package qemu

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const (
	// PrintAddress is where a guest finds the printers of this computer: an
	// address on QEMU's user network that only the guest has.
	PrintAddress = "10.0.2.100:631"
	// PrintForwarder is the corral command that answers there.
	PrintForwarder = "ipp-forward"
)

// corralBinary is the corral that QEMU starts for the printers. A plugin such
// as corral-windows is not it.
var corralBinary = func() string {
	exe, err := os.Executable()
	if err == nil && !strings.HasPrefix(filepath.Base(exe), "corral-") {
		return exe
	}
	if found, err := exec.LookPath("corral"); err == nil {
		return found
	}
	return "corral"
}

// printForward is the part of -netdev that leads the guest to the printers.
// QEMU splits the command like a shell, and a comma in an option is doubled.
func printForward(dir string) string {
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	command := fmt.Sprintf("%s %s %s", quote(corralBinary()), PrintForwarder, quote(filepath.Join(dir, "print-jobs")))
	return ",guestfwd=tcp:" + PrintAddress + "-cmd:" + strings.ReplaceAll(command, ",", ",,")
}

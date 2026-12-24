package qemu

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"

	"github.com/tuna-os/corral/pkg/logging"
)

// logEnd is how much of a log a person gets to read.
const logEnd = 64 << 10

// VMLogs are the ends of the logs of one VM, as plain text.
type VMLogs struct {
	// QEMU is what the hypervisor said: a missing file, a refused device.
	QEMU string `json:"qemu"`
	// Serial is what the guest wrote to its serial port.
	Serial string `json:"serial"`
}

// GetLogs reads the logs of a VM. A log that does not exist is empty.
func GetLogs(name string) (VMLogs, error) {
	if err := CheckVMName(name); err != nil {
		return VMLogs{}, err
	}
	dir := filepath.Join(VMHome(), name)
	if _, err := os.Stat(dir); err != nil {
		return VMLogs{}, fmt.Errorf("VM %q does not exist: %w", name, err)
	}
	serial, err := readEnd(SerialLogPath(name))
	if err != nil {
		return VMLogs{}, err
	}
	said, err := readEnd(filepath.Join(dir, directLog))
	if err != nil {
		return VMLogs{}, err
	}
	if said == "" && userSystemd() {
		// With a systemd session, QEMU writes to the journal.
		out, err := journalRun("--user", "-u", "corral-"+name, "-n", "200", "--no-pager", "-o", "short-iso")
		if err == nil {
			said = plain(string(out))
		}
	}
	return VMLogs{QEMU: said, Serial: serial}, nil
}

func readEnd(path string) (string, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer logging.Close(f)
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	from := max(info.Size()-logEnd, 0)
	data, err := io.ReadAll(io.NewSectionReader(f, from, logEnd))
	if err != nil {
		return "", err
	}
	text := string(data)
	if from > 0 {
		// Not half a line.
		_, text, _ = strings.Cut(text, "\n")
	}
	return plain(text), nil
}

// terminalCodes are the colours and cursor moves that a guest writes.
var terminalCodes = regexp.MustCompile(`\x1b(\[[0-9;?=>]*[A-Za-z@]|\][^\x07\x1b]*(\x07|\x1b\\)|[()][A-Z0-9]|[=>A-Za-z0-9])`)

// plain takes out what is for a terminal and not for a reader.
func plain(text string) string {
	text = strings.ReplaceAll(terminalCodes.ReplaceAllString(text, ""), "\r\n", "\n")
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if r == '\r' {
			return '\n'
		}
		if unicode.IsControl(r) || r == unicode.ReplacementChar {
			return -1
		}
		return r
	}, text))
}

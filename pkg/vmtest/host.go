package vmtest

import (
	"fmt"
	"os/exec"
	"strings"

	"github.com/tuna-os/corral/pkg/shell"
)

// Host commands the harness runs itself: ssh-keygen, ssh and ffmpeg. The
// derived image is built by pkg/image/build, which has its own seams.

var runner shell.Runner = shell.Real{}

// SetRunner overrides the command runner (for unit tests).
func SetRunner(r shell.Runner) { runner = r }

// lookPath is a seam so a test can pretend a binary is or is not installed.
var lookPath = exec.LookPath

func commandOutput(out []byte, err error) string {
	if msg := strings.TrimSpace(string(out)); msg != "" {
		return msg
	}
	return err.Error()
}

func report(progress func(string), format string, args ...any) {
	if progress != nil {
		progress(fmt.Sprintf(format, args...))
	}
}

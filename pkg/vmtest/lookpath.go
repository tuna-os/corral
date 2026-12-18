package vmtest

import (
	"os/exec"

	"github.com/tuna-os/corral/pkg/image/build"
)

// lookPath is the harness's binary-lookup seam. The image builder has its own
// seam for its own tests; this one remains for the VM-host checks (ssh,
// ffmpeg) and key generation.
var lookPath = exec.LookPath

// SetLookPath overrides binary lookup for the image builder (tests). It is
// kept here so existing callers do not have to import pkg/image/build.
func SetLookPath(f func(string) (string, error)) {
	if f == nil {
		lookPath = exec.LookPath
	} else {
		lookPath = f
	}
	build.SetLookPath(f)
}

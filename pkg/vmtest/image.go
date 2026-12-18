package vmtest

import (
	"fmt"
	"strings"

	"github.com/tuna-os/corral/pkg/image/build"
	"github.com/tuna-os/corral/pkg/image/layer"
	"github.com/tuna-os/corral/pkg/shell"
)

// runner runs the harness's own host commands (ssh-keygen). Image builds run
// through pkg/image/build's runner.
var runner shell.Runner = shell.Real{}

// The image-building half of a run lives in pkg/image/build. The aliases and
// wrappers below keep vmtest's public API stable while callers move over.

// Layer engines.
const (
	EngineAuto    = build.EngineAuto
	EngineRemora  = build.EngineRemora
	EngineBuiltin = build.EngineBuiltin
)

// packageManager is the package manager detected in the base image.
type packageManager = layer.PackageManager

// Layered describes what the layering step produced.
type Layered = build.Layered

// DerivedTag is the local tag the derived image is built as.
func DerivedTag(name string) string { return build.DerivedTag(name) }

// SetRunner overrides the command runner (for unit tests).
func SetRunner(r shell.Runner) {
	runner = r
	build.SetRunner(r)
}

// DetectPackageManager reports how the image installs software, by looking
// for the binary in the image filesystem.
func DetectPackageManager(image string, sudo bool) (packageManager, error) {
	return build.DetectPackageManager(image, sudo)
}

// fetchBase makes sure the base image is in local podman storage.
func fetchBase(image string, sudo bool, progress func(string)) error {
	return build.FetchBase(image, sudo, progress)
}

// BuildLayer builds the derived image for spec, or reports that none is
// needed. contextDir is caller-owned and holds the temporary build context.
func BuildLayer(spec *Spec, authorizedKey, contextDir string, progress func(string)) (Layered, error) {
	if !spec.needsLayer() {
		report(progress, "no users, packages or hooks requested — testing %s exactly as published", spec.Bootc)
		return Layered{Image: spec.Bootc, Base: spec.Bootc}, nil
	}
	return build.BuildLayer(buildSpec(spec), authorizedKey, contextDir, progress)
}

// buildSpec translates a manifest into the image builder's input. This is the
// harness boundary: pkg/image/build knows nothing about the test manifest or
// its provision modes.
func buildSpec(spec *Spec) *build.Spec {
	return &build.Spec{
		Name:   spec.Name,
		Base:   spec.Bootc,
		Sudo:   spec.Sudo,
		Engine: spec.LayerEngine,
		Layer:  spec.layerConfig(),
	}
}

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

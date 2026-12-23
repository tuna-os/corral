package build

import (
	"fmt"
	"regexp"
	"strings"
)

// Identity is what container storage says an image reference resolved to. A
// tag moves; these do not.
type Identity struct {
	// ID is the image's config digest.
	ID string `json:"id,omitempty"`
	// Digest is the manifest digest. For an image built on this host it names
	// a local manifest, not one a registry serves.
	Digest string `json:"digest,omitempty"`
}

var sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Inspect resolves an image that is already in local storage. It never pulls:
// an identity read after a fresh pull could describe different bytes from the
// ones that were used.
func Inspect(image string, sudo bool) (Identity, error) {
	name, args := podmanCmd(sudo, "image", "inspect", "--format", "{{.Id}} {{.Digest}}", image)
	out, err := runner.Run(name, args...)
	if err != nil {
		return Identity{}, fmt.Errorf("podman image inspect %s: %s", image, commandOutput(out, err))
	}
	var identity Identity
	fields := strings.Fields(lastLine(string(out)))
	if len(fields) > 0 {
		identity.ID = sha256Ref(fields[0])
	}
	if len(fields) > 1 {
		identity.Digest = sha256Ref(fields[1])
	}
	if identity.ID == "" || identity.Digest == "" {
		return identity, fmt.Errorf("podman reported no complete identity for %s", image)
	}
	return identity, nil
}

// sha256Ref normalises a digest to sha256:<hex>, or returns nothing for a
// value that is not one.
func sha256Ref(value string) string {
	hex := strings.TrimPrefix(value, "sha256:")
	if !sha256Hex.MatchString(hex) {
		return ""
	}
	return "sha256:" + hex
}

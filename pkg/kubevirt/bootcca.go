//go:build bootc

package kubevirt

import (
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"strings"
)

// builderCA returns the certificates that the builder VM must trust besides the
// usual ones: those of a registry that has a certificate of the site. It is empty
// when CORRAL_BOOTC_CA_FILE names no file. They go into a Secret of the cluster, so
// a file with anything else in it, such as a private key, is refused.
func builderCA() (string, error) {
	file := strings.TrimSpace(os.Getenv("CORRAL_BOOTC_CA_FILE"))
	if file == "" {
		return "", nil
	}
	rest, err := os.ReadFile(file)
	if err != nil {
		return "", fmt.Errorf("CORRAL_BOOTC_CA_FILE: %w", err)
	}
	var out strings.Builder
	for {
		var block *pem.Block
		if block, rest = pem.Decode(rest); block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			return "", fmt.Errorf("CORRAL_BOOTC_CA_FILE: %s has a %s. It may have certificates only", file, block.Type)
		}
		out.Write(pem.EncodeToMemory(&pem.Block{Type: block.Type, Bytes: block.Bytes}))
	}
	if out.Len() == 0 {
		return "", errors.New("CORRAL_BOOTC_CA_FILE: no certificate in " + file)
	}
	// A Secret holds 1 MiB, and the rest of the script needs room too.
	if out.Len() > 256<<10 {
		return "", fmt.Errorf("CORRAL_BOOTC_CA_FILE: %s is too big. Give it the certificates of your site only", file)
	}
	return out.String(), nil
}

// builderCAB64 is builderCA for the cloud-init. The build has already ended when the
// file is no good: see bootcBuildDisk.
func builderCAB64() string {
	ca, err := builderCA()
	if err != nil {
		return ""
	}
	return base64.StdEncoding.EncodeToString([]byte(ca))
}

//go:build bootc

package kubevirt

import (
	"bytes"
	"encoding/base64"
	"encoding/pem"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/shell"
)

func pemFile(t *testing.T, types ...string) string {
	t.Helper()
	var data []byte
	for _, typ := range types {
		data = append(data, "a comment\n"...)
		data = append(data, pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: []byte("bytes of " + typ)})...)
	}
	file := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(file, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestBuilderCA(t *testing.T) {
	t.Setenv("CORRAL_REGISTRY_MIRROR", "mirror.example.com")
	t.Setenv("CORRAL_BOOTC_CA_FILE", "")
	if s := builderScript("ghcr.io/x/y:1", "key", "", nil); !strings.Contains(s, `insecure = true`) || !strings.Contains(s, "corral-ca.b64\n    content: \"\"") {
		t.Error("without a CA the script changed")
	}

	t.Setenv("CORRAL_BOOTC_CA_FILE", pemFile(t, "CERTIFICATE", "CERTIFICATE"))
	script := builderScript("ghcr.io/x/y:1", "key", "", nil)
	m := regexp.MustCompile(`corral-ca\.b64\n    content: "([^"]+)"`).FindStringSubmatch(script)
	if m == nil {
		t.Fatal("no CA in the script")
	}
	ca, err := base64.StdEncoding.DecodeString(m[1])
	if err != nil || strings.Count(string(ca), "BEGIN CERTIFICATE") != 2 || strings.Contains(string(ca), "comment") {
		t.Errorf("%v: %s", err, ca)
	}
	if strings.Contains(script, "insecure = true") {
		t.Error("a mirror whose CA is known may go without TLS")
	}
	if strings.Index(script, "update-ca-trust") > strings.Index(script, "podman pull") {
		t.Error("the CA comes after the pull")
	}

	// The cache in the cluster has no TLS.
	t.Setenv("CORRAL_REGISTRY_MIRROR", "")
	f := shell.NewFake()
	SetPackageRunner(f)
	t.Cleanup(func() { SetPackageRunner(shell.DefaultKubectl) })
	f.AddPrefixResponse("kubectl get svc registry-cache", "registry-cache", nil)
	if !strings.Contains(builderScript("ghcr.io/x/y:1", "key", "", nil), "insecure = true") {
		t.Error("the cache of the cluster must have TLS now")
	}
}

// A file that is no good ends a build before anything happens. A rebuild would
// delete the old disk first.
func TestBuilderCAIsNoGood(t *testing.T) {
	for file, want := range map[string]string{
		filepath.Join(t.TempDir(), "gone"):       "no such file",
		pemFile(t):                               "no certificate",
		pemFile(t, "CERTIFICATE", "PRIVATE KEY"): "has a PRIVATE KEY",
	} {
		t.Setenv("CORRAL_BOOTC_CA_FILE", file)
		f := shell.NewFake()
		SetPackageRunner(f)
		t.Cleanup(func() { SetPackageRunner(shell.DefaultKubectl) })
		_, err := bootcBuildDisk(Kube{}, "web", "lab", "example.com/x:1", "key", "10Gi", "fast", "", nil, "", &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("build: got %v, want %q", err, want)
		}
		err = bootcRebuild(Kube{}, "web", "lab", "example.com/x:1", "key", "10Gi", "", &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("rebuild: got %v, want %q", err, want)
		}
		if calls := f.Calls(); len(calls) != 0 {
			t.Errorf("it did something: %v", calls)
		}
	}
}

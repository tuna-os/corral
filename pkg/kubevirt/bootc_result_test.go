//go:build bootc

package kubevirt

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/tuna-os/corral/pkg/shell"
)

// endedBuilder answers for a builder that is off, with nothing on its console.
// disk is what the pod that reads the disk says.
func endedBuilder(t *testing.T, disk, pod string) *shell.Fake {
	t.Helper()
	old := builderPoll
	builderPoll = time.Microsecond
	t.Cleanup(func() { builderPoll = old })
	f := shell.NewFake()
	SetPackageRunner(f)
	t.Cleanup(func() { SetPackageRunner(shell.DefaultKubectl) })
	f.AddPrefixResponse("kubectl delete pod web-sizecheck", "", nil)
	f.AddPrefixResponse("kubectl get pod -n lab", "", nil)
	f.AddPrefixResponse("kubectl get vmi web-bootc-builder", "Succeeded", nil)
	f.AddPrefixResponse("kubectl get vm web-bootc-builder", "example.com/desk:1", nil)
	f.AddPrefixResponse("kubectl get pvc web-bootc-disk", "{}", nil)
	f.AddPrefixResponse("kubectl apply -f -", "", nil)
	f.AddPrefixResponse("kubectl get pod web-sizecheck", pod, nil)
	f.AddPrefixResponse("kubectl logs web-sizecheck", disk, nil)
	return f
}

func TestBuilderResultIsOnTheDisk(t *testing.T) {
	for name, c := range map[string]struct{ disk, pod, err string }{
		"done":         {"CORRAL_BUILD_OK   ", "Succeeded", ""},
		"failed":       {"CORRAL_BUILD_FAIL pull   ", "Succeeded", "CORRAL_BUILD_FAIL pull"},
		"stopped":      {"CORRAL_BUILD_START", "Succeeded", "before the build was done"},
		"empty disk":   {"", "Succeeded", "before the build was done"},
		"not readable": {"CORRAL_BUILD_OK", "Pending", "cannot be read"},
	} {
		t.Run(name, func(t *testing.T) {
			endedBuilder(t, c.disk, c.pod)
			err := Kube{}.waitForBuilderVM("web-bootc-builder", "lab", &bytes.Buffer{})
			if c.err == "" && err != nil || c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)) {
				t.Errorf("got %v, want %q", err, c.err)
			}
			_, _, ready, failed := bootcResumeState(Kube{}, "web", "lab")
			if ready != (c.err == "") || failed == ready {
				t.Errorf("resume: ready %v, failed %v", ready, failed)
			}
		})
	}
}

func TestBuilderResultPodDoesNotStart(t *testing.T) {
	endedBuilder(t, "", "").AddPrefixResponse("kubectl apply -f -", "", errors.New("no right"))
	if err := (Kube{}).waitForBuilderVM("web-bootc-builder", "lab", &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "no right") {
		t.Errorf("got %v", err)
	}
}

// The builder's own function writes, and the pod's own command reads.
func TestBuilderResultRoundTrip(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("needs bash")
	}
	fake := endedBuilder(t, "", "Succeeded")
	if _, err := (Kube{}).bootcDiskResult("web-bootc-builder", "lab"); err != nil {
		t.Fatal(err)
	}
	var read string
	for _, call := range fake.Calls() {
		if m := regexp.MustCompile(`"command": \["sh", "-c", "(.*)"\]`).FindStringSubmatch(call.Stdin); m != nil {
			read = m[1]
		}
	}
	write := regexp.MustCompile(`(?s)\n( +result\(\) \{.*?\n      \})`).FindString(builderCloudInit)
	if read == "" || write == "" {
		t.Fatalf("read %q, write %q", read, write)
	}
	disk := filepath.Join(t.TempDir(), "disk.img")
	if err := os.WriteFile(disk, bytes.Repeat([]byte{0xff}, 1<<20), 0o600); err != nil {
		t.Fatal(err)
	}
	write = strings.ReplaceAll(write, "/dev/disk/by-id/virtio-target", disk)
	write = strings.ReplaceAll(write, "/dev/ttyS0", os.DevNull)
	for _, want := range []string{"CORRAL_BUILD_FAIL provision", "CORRAL_BUILD_OK"} {
		if out, err := exec.Command(bash, "-c", write+"\nresult '"+want+"'").CombinedOutput(); err != nil { //nolint:gosec // our own script
			t.Fatalf("%v: %s", err, out)
		}
		out, err := exec.Command(bash, "-c", strings.ReplaceAll(read, "/disk/disk.img", disk)).Output() //nolint:gosec // our own script
		if err != nil || strings.TrimSpace(string(out)) != want {
			t.Errorf("read %q, %v; want %q", out, err, want)
		}
	}
	data, err := os.ReadFile(disk) //nolint:gosec // our own file
	if err != nil || len(data) != 1<<20 || data[40*512-1] != 0xff || data[41*512] != 0xff {
		t.Errorf("it wrote outside its sector, or changed the size: %d, %v", len(data), err)
	}
}

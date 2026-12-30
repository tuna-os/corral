//go:build bootc

package kubevirt

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/tuna-os/corral/pkg/shell"
)

const launcher = "virt-launcher-web-bootc-builder-x1"

func waitingFor(image, reason, message string) string {
	return `{"status":{"initContainerStatuses":[{"image":"launcher","state":{"terminated":{}}}],"containerStatuses":[
		{"image":"` + image + `","state":{"waiting":{"reason":"` + reason + `","message":"` + message + `"}}}]}}`
}

// A builder whose image never comes ends after some minutes, and says which image.
func TestBuilderImageDoesNotCome(t *testing.T) {
	t.Setenv("CORRAL_BOOTC_BUILDER_IMAGE", "mine/fedora:42")
	oldPoll, oldPatience := builderPoll, pullPatience
	builderPoll, pullPatience = time.Microsecond, 0
	t.Cleanup(func() { builderPoll, pullPatience = oldPoll, oldPatience })
	f := shell.NewFake()
	SetPackageRunner(f)
	t.Cleanup(func() { SetPackageRunner(shell.DefaultKubectl) })
	f.AddPrefixResponse("kubectl get pod -n lab", launcher, nil)
	f.AddPrefixResponse("kubectl logs", "", nil)
	f.AddPrefixResponse("kubectl get pod "+launcher, waitingFor("mine/fedora:42", "ErrImagePull", "no such host"), nil)
	var out bytes.Buffer
	err := Kube{}.waitForBuilderVM("web-bootc-builder", "lab", &out)
	if err == nil || !strings.Contains(err.Error(), "mine/fedora:42: ErrImagePull: no such host") || !strings.Contains(err.Error(), "set CORRAL_BOOTC_BUILDER_IMAGE") {
		t.Errorf("got %v", err)
	}
	if strings.Count(out.String(), "cannot get the image") != 1 {
		t.Errorf("the output: %q", out.String())
	}
}

func TestPullTrouble(t *testing.T) {
	f := shell.NewFake()
	SetPackageRunner(f)
	t.Cleanup(func() { SetPackageRunner(shell.DefaultKubectl) })
	var p pullTrouble
	var out bytes.Buffer
	look := func(state string) error {
		f.AddPrefixResponse("kubectl get pod -n lab", launcher, nil)
		f.AddPrefixResponse("kubectl get pod "+launcher, state, nil)
		return p.check(Kube{}, "web-bootc-builder", "lab", &out)
	}
	for _, state := range []string{
		waitingFor("other:1", "ErrImagePull", "refused"),
		waitingFor("other:1", "ImagePullBackOff", "Back-off"),
	} {
		if err := look(state); err != nil {
			t.Fatalf("at once: %v", err)
		}
	}
	if s := out.String(); !strings.Contains(s, "refused") || strings.Contains(s, "Back-off") {
		t.Errorf("the output: %q", s)
	}
	p.since = time.Now().Add(-pullPatience)
	err := look(waitingFor("other:1", "ImagePullBackOff", "Back-off"))
	if err == nil || !strings.Contains(err.Error(), "refused") || strings.Contains(err.Error(), "CORRAL_BOOTC") {
		t.Errorf("after the patience: %v", err)
	}
	// It came, so the next trouble has its own time.
	if err := look(waitingFor("other:1", "ContainerCreating", "")); err != nil || !p.since.IsZero() {
		t.Errorf("%v, %v", err, p.since)
	}
}

// Without internet, no other image than KubeVirt's is there to read the disk.
func TestDiskReaderImage(t *testing.T) {
	f := shell.NewFake()
	SetPackageRunner(f)
	t.Cleanup(func() { SetPackageRunner(shell.DefaultKubectl) })
	for answer, want := range map[string]string{
		"":                                  "busybox", // an old KubeVirt
		"quay.io/kubevirt/virt-launcher:v1": "quay.io/kubevirt/virt-launcher:v1",
	} {
		f.AddPrefixResponse("kubectl get vmi web-bootc-builder -n lab -o jsonpath={.status.launcherContainerImageVersion}", answer, nil)
		if got := (Kube{}).diskReaderImage("web-bootc-builder", "lab"); got != want {
			t.Errorf("%q: got %s, want %s", answer, got, want)
		}
	}
}

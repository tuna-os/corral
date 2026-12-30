//go:build bootc

package kubevirt

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"
)

// pullPatience is how long a registry may be away before a build gives up.
// Kubernetes tries again all the time, so a short trouble ends by itself.
var pullPatience = 5 * time.Minute

// pullTrouble watches a builder whose images do not come. Without it, a build
// waits for its whole timeout and does not say why.
type pullTrouble struct {
	since time.Time
	said  string
}

// check says once what is wrong, and fails when it lasts.
func (p *pullTrouble) check(k Kube, builder, namespace string, progress io.Writer) error {
	image, why := k.imageThatFails(builder, namespace)
	if image == "" {
		p.since = time.Time{}
		return nil
	}
	if p.since.IsZero() {
		p.since = time.Now()
	}
	// ImagePullBackOff comes after the reason, and says less.
	if p.said == "" || !strings.HasPrefix(why, "ImagePullBackOff") {
		if why != p.said {
			if _, err := fmt.Fprintf(progress, "  the cluster cannot get the image %s yet: %s\n", image, why); err != nil {
				return err
			}
		}
		p.said = why
	}
	if time.Since(p.since) < pullPatience {
		return nil
	}
	err := fmt.Errorf("the cluster cannot get the image %s: %s", image, p.said)
	if image == builderImage() {
		err = fmt.Errorf("%w\nIt is the VM that installs the disk. To use a copy of your own, set CORRAL_BOOTC_BUILDER_IMAGE", err)
	}
	return err
}

type containerState struct {
	Image string `json:"image"`
	State struct {
		Waiting *struct {
			Reason  string `json:"reason"`
			Message string `json:"message"`
		} `json:"waiting"`
	} `json:"state"`
}

// imageThatFails returns an image that the node of the builder cannot pull, and
// why. Both are empty when there is none, or when nobody knows.
func (k Kube) imageThatFails(builder, namespace string) (image, why string) {
	pod := k.builderLauncherPod(builder, namespace)
	if pod == "" {
		return "", ""
	}
	out, err := k.runPkg("kubectl", "get", "pod", pod, "-n", namespace, "-o", "json")
	if err != nil {
		return "", ""
	}
	var p struct {
		Status struct {
			Init []containerState `json:"initContainerStatuses"`
			Main []containerState `json:"containerStatuses"`
		} `json:"status"`
	}
	if json.Unmarshal(out, &p) != nil {
		return "", ""
	}
	for _, c := range append(p.Status.Init, p.Status.Main...) {
		if w := c.State.Waiting; w != nil {
			switch w.Reason {
			case "ErrImagePull", "ImagePullBackOff", "InvalidImageName", "ErrImageNeverPull":
				return c.Image, w.Reason + ": " + w.Message
			}
		}
	}
	return "", ""
}

// diskReaderImage has a shell and dd. The builder's own Pod has KubeVirt's image,
// which has both, and is on the node already: a cluster without internet gets no
// other one.
func (k Kube) diskReaderImage(builder, namespace string) string {
	if pod := k.builderLauncherPod(builder, namespace); pod != "" {
		out, err := k.runPkg("kubectl", "get", "pod", pod, "-n", namespace,
			"-o", `jsonpath={.spec.containers[?(@.name=="compute")].image}`)
		if image := strings.TrimSpace(string(out)); err == nil && image != "" {
			return image
		}
	}
	return "busybox"
}

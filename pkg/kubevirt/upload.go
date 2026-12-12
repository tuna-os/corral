package kubevirt

import (
	"io"
	"os/exec"

	"github.com/tuna-os/corral/pkg/shell"
)

// UploadDataVolume uploads a local disk image (already staged on this
// machine's filesystem — see pkg/web's handler, which streams the browser's
// upload to a temp file first) into a new DataVolume via the CDI upload
// proxy. Reuses `virtctl image-upload` rather than re-implementing CDI's
// upload protocol (UploadTokenRequest + streaming to cdi-uploadproxy with a
// bearer token) — virtctl already does that robustly, including retries and
// progress reporting on its combined output.
//
// storageClass "" lets CDI/the cluster pick its default. --insecure is
// passed because CDI's uploadproxy typically serves a self-signed cert
// unless the cluster operator has wired in a trusted one — same trust model
// as this package's other unauthenticated-by-default cluster-internal
// traffic (the tailnet + K8s RBAC are the actual auth boundary, not TLS
// chain validation here).
func UploadDataVolume(name, namespace, imagePath, size, storageClass string, progress io.Writer) error {
	return UploadDataVolumeTo("", name, namespace, imagePath, size, storageClass, progress)
}

// UploadDataVolumeTo is UploadDataVolume for one kubeconfig context. An empty
// context means the one Corral selected (CORRAL_KUBE_CONTEXT), as for every
// other kubectl and virtctl call: an upload that goes to the kubeconfig's
// current context puts the disk in one cluster and its VM in another.
func UploadDataVolumeTo(context, name, namespace, imagePath, size, storageClass string, progress io.Writer) error {
	if namespace == "" {
		namespace = DefaultNamespace
	}
	virtctl, err := NewClient(namespace).Virtctl()
	if err != nil {
		return err
	}

	args := []string{"image-upload", "dv", name, "-n", namespace,
		"--image-path", imagePath, "--size", size, "--insecure"}
	if storageClass != "" {
		args = append(args, "--storage-class", storageClass)
	}
	cmd := uploadCommand(context, virtctl, args...)
	cmd.Stdout = progress
	cmd.Stderr = progress
	return cmd.Run()
}

// uploadCommand builds the virtctl call. It is not a Runner call because the
// upload reports progress as it goes, so the context is bound here.
func uploadCommand(context, virtctl string, args ...string) *exec.Cmd {
	if context != "" {
		return shell.CommandForContext(context, virtctl, args...)
	}
	return shell.Command(virtctl, args...)
}

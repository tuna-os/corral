package kubevirt

import "testing"

// The upload is the one virtctl call that does not go through a Runner, so
// nothing else binds its context. A bare command runs in the kubeconfig's
// current context, which is not always the one Corral works in.
func TestUploadCommand_BindsTheKubeContext(t *testing.T) {
	t.Setenv("CORRAL_KUBE_CONTEXT", "selected")

	for _, tc := range []struct {
		name    string
		context string
		want    string
	}{
		{"a named context", "prod-b", "--context=prod-b"},
		{"no context named: the one Corral selected", "", "--context=selected"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := uploadCommand(tc.context, "/usr/bin/virtctl", "image-upload", "dv", "web-disk")
			if len(cmd.Args) < 2 || cmd.Args[1] != tc.want {
				t.Fatalf("virtctl arguments = %v, want %s first", cmd.Args[1:], tc.want)
			}
		})
	}
}

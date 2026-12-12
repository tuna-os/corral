package backend

import (
	"os"
	"testing"

	"github.com/tuna-os/corral/pkg/types"
)

func TestActivateContextSetsOnlyTheBackendsVariable(t *testing.T) {
	vars := []string{"CORRAL_KUBE_CONTEXT", "CORRAL_INCUS_REMOTE", "CORRAL_LIBVIRT_URI"}
	cases := []struct {
		ref  types.InstanceRef
		want string // the variable that changes, or "" for none
	}{
		{types.InstanceRef{Backend: "kubevirt", Context: "prod"}, "CORRAL_KUBE_CONTEXT"},
		{types.InstanceRef{Backend: "incus", Context: "prod"}, "CORRAL_INCUS_REMOTE"},
		{types.InstanceRef{Backend: "libvirt", Context: "prod"}, "CORRAL_LIBVIRT_URI"},
		{types.InstanceRef{Backend: "qemu", Context: "prod"}, ""},
		{types.InstanceRef{Backend: "vsphere", Context: "prod"}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.ref.Backend, func(t *testing.T) {
			for _, v := range vars {
				t.Setenv(v, "unchanged")
			}
			ActivateContext(tc.ref)
			for _, v := range vars {
				want := "unchanged"
				if v == tc.want {
					want = "prod"
				}
				if got := os.Getenv(v); got != want {
					t.Errorf("%s = %q, want %q", v, got, want)
				}
			}
		})
	}
}

// SnapshotContexts puts every context variable back as it was, unsetting the
// ones that were unset, so a long-lived session keeps its default (#824).
func TestSnapshotContextsRestoresSetAndUnsetVariables(t *testing.T) {
	t.Setenv("CORRAL_KUBE_CONTEXT", "home")
	t.Setenv("CORRAL_INCUS_REMOTE", "")
	_ = os.Unsetenv("CORRAL_INCUS_REMOTE")
	t.Setenv("CORRAL_LIBVIRT_URI", "qemu:///system")

	restore := SnapshotContexts()
	ActivateContext(types.InstanceRef{Backend: "kubevirt", Context: "lab-ctx"})
	ActivateContext(types.InstanceRef{Backend: "incus", Context: "lab"})
	ActivateContext(types.InstanceRef{Backend: "libvirt", Context: "qemu+ssh://hv/system"})
	restore()

	if got := os.Getenv("CORRAL_KUBE_CONTEXT"); got != "home" {
		t.Errorf("CORRAL_KUBE_CONTEXT = %q, want %q", got, "home")
	}
	if got, set := os.LookupEnv("CORRAL_INCUS_REMOTE"); set {
		t.Errorf("CORRAL_INCUS_REMOTE = %q, want it unset", got)
	}
	if got := os.Getenv("CORRAL_LIBVIRT_URI"); got != "qemu:///system" {
		t.Errorf("CORRAL_LIBVIRT_URI = %q, want %q", got, "qemu:///system")
	}
}

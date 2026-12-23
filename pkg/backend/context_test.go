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

// Restoring puts back every variable as it was, including one that was unset:
// an empty CORRAL_INCUS_REMOTE and a missing one are not the same state.
func TestSnapshotContextsRestoresSetEmptyAndUnset(t *testing.T) {
	t.Setenv("CORRAL_KUBE_CONTEXT", "home")
	t.Setenv("CORRAL_LIBVIRT_URI", "")
	t.Setenv("CORRAL_INCUS_REMOTE", "") // registers the cleanup for the Unsetenv
	if err := os.Unsetenv("CORRAL_INCUS_REMOTE"); err != nil {
		t.Fatal(err)
	}

	restore := SnapshotContexts()
	for _, b := range []string{"kubevirt", "incus", "libvirt"} {
		ActivateContext(types.InstanceRef{Backend: b, Context: "lab"})
	}
	restore()

	if got := os.Getenv("CORRAL_KUBE_CONTEXT"); got != "home" {
		t.Errorf("CORRAL_KUBE_CONTEXT = %q, want home", got)
	}
	if got, set := os.LookupEnv("CORRAL_LIBVIRT_URI"); got != "" || !set {
		t.Errorf("CORRAL_LIBVIRT_URI = %q (set %v), want set and empty", got, set)
	}
	if got, set := os.LookupEnv("CORRAL_INCUS_REMOTE"); set {
		t.Errorf("CORRAL_INCUS_REMOTE = %q, want it unset", got)
	}
}

//go:build bootc

package kubevirt

import (
	"slices"
	"testing"

	"github.com/tuna-os/corral/pkg/shell"
)

// Tailnet access for bootc VMs comes from the Tailscale operator proxy
// (ApplyProxy), not in-guest tailscale. The final bootc VM boots the installed
// disk via UEFI and carries no cloud-init disk of its own.
func TestGenerateBootcVM_NoInGuestCloudInit(t *testing.T) {
	vm := GenerateBootcVM("testvm", "myns", "testvm-bootc-disk",
		"quay.io/centos-bootc/centos-bootc:stream9", "ssh-ed25519 AAAAKEY u@h", "4G", 2, "")
	if vm == nil {
		t.Fatal("GenerateBootcVM returned nil (bootc plugin not compiled in?)")
	}

	vmiSpec := vm["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
	for _, v := range vmiSpec["volumes"].([]map[string]any) {
		if _, ok := v["cloudInitNoCloud"]; ok {
			t.Error("final bootc VM must not carry a cloud-init disk (key baked at build, tailnet via operator proxy)")
		}
	}

	// It must boot from the disk PVC, not a kernelBoot container.
	if _, ok := vmiSpec["domain"].(map[string]any)["firmware"].(map[string]any)["kernelBoot"]; ok {
		t.Error("final bootc VM must boot via UEFI firmware, not kernelBoot")
	}
}

func TestGenerateBlockPVC_StorageClass(t *testing.T) {
	pvc := generateBlockPVC("myvm-bootc-disk", "myns", "50Gi", "topolvm-ssd")
	spec := pvc["spec"].(map[string]any)
	if spec["storageClassName"] != "topolvm-ssd" {
		t.Errorf("storageClassName = %v, want topolvm-ssd", spec["storageClassName"])
	}
}

func TestGenerateBlockPVC_EmptyStorageClass(t *testing.T) {
	pvc := generateBlockPVC("myvm-bootc-disk", "myns", "50Gi", "")
	spec := pvc["spec"].(map[string]any)
	if _, ok := spec["storageClassName"]; ok {
		t.Error("storageClassName should not be set when empty (cluster default applies)")
	}
}

func TestBootcTargetPVC_AccessModes(t *testing.T) {
	const (
		rwxFilesystemProfile = `{"status":{"claimPropertySets":[{"accessModes":["ReadWriteMany","ReadWriteOnce"]}]}}`
		rwxBlockProfile      = `{"status":{"claimPropertySets":[{"accessModes":["ReadWriteMany"],"volumeMode":"Block"}]}}`
	)

	tests := []struct {
		name           string
		storageProfile string
		wantAccessMode string
		wantVolumeMode string
	}{
		{
			name:           "RWX Filesystem gives RWX with Filesystem",
			storageProfile: rwxFilesystemProfile,
			wantAccessMode: "ReadWriteMany",
			wantVolumeMode: "Filesystem",
		},
		{
			name:           "RWX Block-only stays RWO with Filesystem",
			storageProfile: rwxBlockProfile,
			wantAccessMode: "ReadWriteOnce",
			wantVolumeMode: "Filesystem",
		},
		{
			name:           "no profile gives RWO with Filesystem",
			wantAccessMode: "ReadWriteOnce",
			wantVolumeMode: "Filesystem",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := shell.NewFake()
			if tc.storageProfile != "" {
				r.AddResponseKV("kubectl", []string{"get", "storageprofile", "ceph-block", "-o", "json"}, tc.storageProfile, nil)
			}

			pvc := bootcTargetPVC(KubeWith(r), "myvm", "myns", "80Gi", "ceph-block")
			spec := pvc["spec"].(map[string]any)
			gotModes, _ := spec["accessModes"].([]string)
			if !slices.Equal(gotModes, []string{tc.wantAccessMode}) {
				t.Errorf("accessModes = %v, want [%s]", gotModes, tc.wantAccessMode)
			}
			if spec["volumeMode"] != tc.wantVolumeMode {
				t.Errorf("volumeMode = %v, want %s", spec["volumeMode"], tc.wantVolumeMode)
			}
			if spec["storageClassName"] != "ceph-block" {
				t.Errorf("storageClassName = %v, want ceph-block", spec["storageClassName"])
			}
			meta := pvc["metadata"].(map[string]any)
			if meta["name"] != "myvm-bootc-disk" {
				t.Errorf("metadata.name = %v, want myvm-bootc-disk", meta["name"])
			}
			labels := meta["labels"].(map[string]any)
			if labels[VMLabel] != "myvm" {
				t.Errorf("labels[%s] = %v, want myvm", VMLabel, labels[VMLabel])
			}
		})
	}
}

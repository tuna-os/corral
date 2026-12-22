package kubevirt

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/shell"
)

func TestGenerateAutounattendSecret_Shape(t *testing.T) {
	secret := GenerateAutounattendSecret("win11", "corral-vms", "<xml/>")
	if secret["kind"] != "Secret" {
		t.Errorf("kind = %v, want Secret", secret["kind"])
	}
	meta := secret["metadata"].(map[string]any)
	if meta["name"] != "win11-autounattend" || meta["namespace"] != "corral-vms" {
		t.Errorf("metadata = %v", meta)
	}
	data := secret["data"].(map[string]any)
	if got, _ := base64.StdEncoding.DecodeString(data["autounattend.xml"].(string)); string(got) != "<xml/>" {
		t.Errorf("data[autounattend.xml] = %v", data["autounattend.xml"])
	}
}

// The Administrator password may be in one applied object only, the Secret,
// and the VM must mount that Secret.
func TestCreateWindowsVM_PasswordIsOnlyInTheSecret(t *testing.T) {
	fake := shell.NewFake()
	fake.AddPrefixResponse("kubectl", "", nil)
	SetApplyRunner(fake)
	SetPackageRunner(fake)
	t.Cleanup(func() {
		SetApplyRunner(shell.Real{})
		SetPackageRunner(shell.Real{})
	})

	password, err := CreateWindowsVM("win11", "vms", "https://example.com/win11.iso", "64Gi", "8Gi", 4, true)
	if err != nil {
		t.Fatal(err)
	}
	inSecret, mounted := false, false
	for _, call := range fake.Calls() {
		var obj struct {
			Kind string            `json:"kind"`
			Data map[string]string `json:"data"`
			Spec struct {
				Template struct {
					Spec struct {
						Volumes []struct {
							Name      string          `json:"name"`
							ConfigMap json.RawMessage `json:"configMap"`
							Secret    struct {
								SecretName string `json:"secretName"`
							} `json:"secret"`
						} `json:"volumes"`
					} `json:"spec"`
				} `json:"template"`
			} `json:"spec"`
		}
		_ = json.Unmarshal([]byte(call.Stdin), &obj)
		if obj.Kind == "Secret" {
			xml, _ := base64.StdEncoding.DecodeString(obj.Data["autounattend.xml"])
			inSecret = inSecret || strings.Contains(string(xml), password)
		}
		if strings.Contains(call.Stdin+strings.Join(call.Args, " "), password) {
			t.Errorf("%s %v carries the password in the clear", call.Name, call.Args)
		}
		for _, v := range obj.Spec.Template.Spec.Volumes {
			if v.Name == "autounattend" {
				mounted = v.Secret.SecretName == "win11-autounattend" && v.ConfigMap == nil
			}
		}
	}
	if !inSecret || !mounted {
		t.Errorf("password in a Secret = %v, VM mounts it = %v; want both", inSecret, mounted)
	}
}

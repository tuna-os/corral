package kubevirt

import (
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/types"
)

func TestDefaultSizes_Gi(t *testing.T) {
	t.Run("boot DataVolume", func(t *testing.T) {
		dv := GenerateBootDataVolume("d", "tailvm", "https://example.com/i.qcow2", "", "")
		pvc := dv["spec"].(map[string]any)["pvc"].(map[string]any)
		got := pvc["resources"].(map[string]any)["requests"].(map[string]any)["storage"]
		if got != "20Gi" {
			t.Errorf("default storage = %v, want 20Gi", got)
		}
	})

	for name, opts := range map[string]types.CreateOpts{
		"blank boot PVC": {Name: "vm", Namespace: "tailvm"},
		"import":         {Name: "vm", Namespace: "tailvm", ImportURL: "https://example.com/i.qcow2"},
	} {
		t.Run(name, func(t *testing.T) {
			_, r := newFeaturesFake(t)
			applyOK(r)
			if err := CreateVM(opts); err != nil {
				t.Fatalf("CreateVM: %v", err)
			}
			var applied []string
			for _, call := range r.Calls() {
				applied = append(applied, call.Stdin)
			}
			all := strings.Join(applied, "\n")
			if !strings.Contains(all, `"storage":"20Gi"`) && !strings.Contains(all, `"storage": "20Gi"`) {
				t.Errorf("no 20Gi storage request applied:\n%s", all)
			}
		})
	}
}

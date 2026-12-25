package kubevirt

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/shell"
)

// limitedVM answers for a VM whose template has these annotations, and applies
// what Corral patches.
type limitedVM struct {
	*shell.Fake
	annotations map[string]string
	patches     int
}

func (v *limitedVM) Run(name string, args ...string) ([]byte, error) {
	switch args[0] {
	case "get":
		return json.Marshal(map[string]any{"metadata": map[string]any{"resourceVersion": "7"},
			"spec": map[string]any{"template": map[string]any{"metadata": map[string]any{"annotations": v.annotations}}}})
	case "patch":
		v.patches++
		var p struct {
			Metadata struct{ ResourceVersion string }
			Spec     struct {
				Template struct {
					Metadata struct{ Annotations map[string]*string }
				}
			}
		}
		if err := json.Unmarshal([]byte(args[len(args)-1]), &p); err != nil {
			return nil, err
		}
		for k, value := range p.Spec.Template.Metadata.Annotations {
			if delete(v.annotations, k); value != nil {
				v.annotations[k] = *value
			}
		}
		return nil, nil
	}
	return v.Fake.Run(name, args...)
}

func displayVM(allow string) *limitedVM {
	return &limitedVM{Fake: shell.NewFake(), annotations: map[string]string{
		displayAnnotation: "hook-sidecar-1", displayAllowsAnnotation: allow,
		hooksAnnotation: `[{"image":"other","args":["--allow=x"]},{"image":"display","args":["--allow=` + allow + `"]}]`,
	}}
}

func TestLimitDisplay(t *testing.T) {
	v := displayVM("clipboard,files,folder")
	k := KubeWith(v)
	limit := func(want string, changed bool, off ...string) {
		t.Helper()
		got, err := k.LimitDisplay("ns", "desk", off...)
		if err != nil || got != changed {
			t.Fatalf("LimitDisplay(%v) = %v, %v", off, got, err)
		}
		if v.annotations[displayAllowsAnnotation] != want {
			t.Errorf("without %v the display allows %q, want %q", off, v.annotations[displayAllowsAnnotation], want)
		}
		hooks := v.annotations[hooksAnnotation]
		if want == "" && strings.Count(hooks, "--allow") != 1 || want != "" && !strings.Contains(hooks, `"--allow=`+want+`"`) {
			t.Errorf("the container gets %s, want %q", hooks, want)
		}
		if !strings.Contains(hooks, `"--allow=x"`) {
			t.Errorf("somebody else's sidecar changed: %s", hooks)
		}
	}
	limit("clipboard,files,folder", false)
	limit("files,folder", true, AllowClipboard, AllowPrinter)
	limit("files,folder", false, AllowClipboard, AllowPrinter)
	limit("", true, AllowClipboard, AllowFiles, AllowFolder)
	// It gives back what the VM allowed, and no printer.
	limit("clipboard,files,folder", true)
	if v.annotations[displayHeldAnnotation] != "" {
		t.Errorf("held back = %q", v.annotations[displayHeldAnnotation])
	}
	// The switches of the VM are written new, so nothing old comes back.
	limit("files,folder", true, AllowClipboard)
	if err := k.SetDisplay("ns", "desk", "display", AllowFolder); err != nil {
		t.Fatal(err)
	}
	limit("folder", false)
}

func TestLimitDisplay_FailsWhenItCannotLimit(t *testing.T) {
	for name, hooks := range map[string]string{"not JSON": "{", "another container": `[{"image":"display"}]`} {
		v := displayVM(AllowClipboard)
		v.annotations[hooksAnnotation] = hooks
		if _, err := KubeWith(v).LimitDisplay("ns", "desk", AllowClipboard); err == nil || v.patches > 0 {
			t.Errorf("%s: %v, %d patches", name, err, v.patches)
		}
	}
	v := displayVM(AllowClipboard)
	v.annotations = map[string]string{}
	if changed, err := KubeWith(v).LimitDisplay("ns", "desk", AllowClipboard); changed || err != nil {
		t.Errorf("a VM without the display: %v, %v", changed, err)
	}
}

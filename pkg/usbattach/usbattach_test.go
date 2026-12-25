package usbattach

import (
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/kubevirt"
)

func TestNotReady_SaysWhatToDo(t *testing.T) {
	for want, s := range map[string]kubevirt.USBState{
		"corral usb on desk":  {Running: true},
		"corral restart desk": {Enabled: true, Running: true},
		"it is off":           {Enabled: true},
	} {
		if err := NotReady("desk", s); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%+v: %v", s, err)
		}
	}
	if err := NotReady("desk", kubevirt.USBState{Enabled: true, Running: true, Ready: true}); err != nil {
		t.Error(err)
	}
}

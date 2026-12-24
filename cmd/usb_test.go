package cmd

import (
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/kubevirt"
)

func TestUSBDevice(t *testing.T) {
	id, err := usbDevice("1050:0407")
	if err != nil || id.Vendor != 0x1050 || id.Product != 0x407 {
		t.Errorf("%+v, %v", id, err)
	}
	for _, bad := range []string{"", "1050", "1050:", "xyz:0407", "11050:0407", "2-1"} {
		if _, err := usbDevice(bad); err == nil {
			t.Errorf("%q is not a device", bad)
		}
	}
}

func TestUSBNotReady_SaysWhatToDo(t *testing.T) {
	for want, s := range map[string]kubevirt.USBState{
		"corral usb on desk":  {Running: true},
		"corral restart desk": {Enabled: true, Running: true},
		"it is off":           {Enabled: true},
	} {
		if err := usbNotReady("desk", s); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%+v: %v", s, err)
		}
	}
	if err := usbNotReady("desk", kubevirt.USBState{Enabled: true, Running: true, Ready: true}); err != nil {
		t.Error(err)
	}
}

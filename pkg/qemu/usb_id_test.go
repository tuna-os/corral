package qemu

import "testing"

func TestParseUSBID(t *testing.T) {
	id, err := ParseUSBID("1050:0407")
	if err != nil || id.Vendor != 0x1050 || id.Product != 0x407 {
		t.Errorf("%+v, %v", id, err)
	}
	for _, bad := range []string{"", "1050", "1050:", "xyz:0407", "11050:0407", "2-1"} {
		if _, err := ParseUSBID(bad); err == nil {
			t.Errorf("%q is not a device", bad)
		}
	}
}

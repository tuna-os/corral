package qemu

import "testing"

func TestRefuseLinkedImage(t *testing.T) {
	cases := map[string]bool{
		`{"format":"qcow2"}`: false,
		`{"format":"raw"}`:   false,
		`{"format":"vmdk"}`:  true,
		`{"format":"vhdx"}`:  true,
		`{}`:                 true,
		`{"format":"qcow2","backing-filename":"/etc/x"}`:                                  true,
		`{"format":"qcow2","format-specific":{"type":"qcow2","data":{"data-file":"/x"}}}`: true,
		`{"format":"qcow2","format-specific":{"type":"qcow2","data":{"compat":"1.1"}}}`:   false,
		`not json`: true,
	}
	for in, wantErr := range cases {
		if _, err := refuseLinkedImage("t.qcow2", []byte(in)); (err != nil) != wantErr {
			t.Errorf("%s: err=%v wantErr=%v", in, err, wantErr)
		}
	}
}

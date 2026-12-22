package bootc

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/types"
)

// Both local targets copy the disk they are given. A disk that names another
// file must be refused before the copy, and the copy must use the format the
// check found.
func TestImport_ChecksTheDiskBeforeCopyingIt(t *testing.T) {
	restoreHome, restoreCreate := vmHome, createLocalVM
	home := t.TempDir()
	vmHome = func() string { return home }
	createLocalVM = func(types.CreateOpts) error { return nil }
	t.Cleanup(func() { vmHome, createLocalVM = restoreHome, restoreCreate })

	disk := filepath.Join(t.TempDir(), "built.qcow2")
	if err := os.WriteFile(disk, []byte("disk"), 0o644); err != nil {
		t.Fatal(err)
	}
	targets := map[string]func() error{
		"qemu": func() error {
			return (QEMUTarget{}).Import(types.InstanceRef{Name: "dev"}, disk, CreateOpts{})
		},
		"libvirt": func() error {
			return (LibvirtTarget{}).Import(types.InstanceRef{Name: "dev"}, disk, CreateOpts{})
		},
	}
	for name, run := range targets {
		for _, tc := range []struct{ info, format string }{
			{`{"format":"qcow2"}`, "qcow2"},
			{`{"format":"raw"}`, "raw"},
			{`{"format":"qcow2","backing-filename":"/etc/hostname"}`, ""},
			{`{"format":"qcow2","format-specific":{"data":{"data-file":"/x"}}}`, ""},
			{`{"format":"vmdk"}`, ""},
		} {
			t.Run(name+" "+tc.info, func(t *testing.T) {
				fake := withFake(t)
				fake.AddPrefixResponse("/fake/bin/qemu-img", "", nil)
				fake.AddPrefixResponse("/fake/bin/qemu-img info", tc.info, nil)
				fake.AddPrefixResponse("virsh", "", nil)
				err := run()
				convert := ""
				for _, call := range fake.Calls() {
					if len(call.Args) > 0 && call.Args[0] == "convert" {
						convert = strings.Join(call.Args, " ")
					}
				}
				if tc.format == "" {
					if err == nil || convert != "" {
						t.Fatalf("err = %v, convert = %q; want a refusal before the copy", err, convert)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if !strings.HasPrefix(convert, "convert -f "+tc.format+" -O qcow2 ") {
					t.Errorf("convert ran as %q, want the format %s", convert, tc.format)
				}
			})
		}
	}
}

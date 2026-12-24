package bootc

import (
	"errors"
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
				home := t.TempDir()
				vmHome = func() string { return home }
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

// Import must never write over a disk that is already there.
func TestImport_NeverReplacesAnotherInstance(t *testing.T) {
	restoreHome, restoreCreate := vmHome, createLocalVM
	home := t.TempDir()
	vmHome = func() string { return home }
	createLocalVM = func(types.CreateOpts) error { return errors.New("no qemu") }
	t.Cleanup(func() { vmHome, createLocalVM = restoreHome, restoreCreate })
	fake := withFake(t)
	fake.AddPrefixResponse("/fake/bin/qemu-img", "", nil)
	fake.AddPrefixResponse("/fake/bin/qemu-img info", `{"format":"raw"}`, nil)
	fake.AddPrefixResponse("virsh", "", nil)

	built := filepath.Join(t.TempDir(), "built.raw")
	theirs := filepath.Join(home, "taken", "disk.qcow2")
	diskDir := t.TempDir()
	otherDomain := filepath.Join(diskDir, "dev.qcow2")
	if err := os.MkdirAll(filepath.Dir(theirs), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{built, theirs, otherDomain} {
		if err := os.WriteFile(path, []byte("precious"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	err := (QEMUTarget{}).Import(types.InstanceRef{Name: "taken"}, built, CreateOpts{})
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("err = %v, want a refusal", err)
	}
	// A failed import gives its name back.
	if err := (QEMUTarget{}).Import(types.InstanceRef{Name: "fresh"}, built, CreateOpts{}); err == nil {
		t.Error("the create error was lost")
	}
	if _, err := os.Stat(filepath.Join(home, "fresh")); !os.IsNotExist(err) {
		t.Errorf("a failed import left its directory: %v", err)
	}

	// Another connection's domain of the same name keeps its disk file.
	if err := (LibvirtTarget{DiskDir: diskDir}).Import(types.InstanceRef{Name: "dev"}, built, CreateOpts{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(diskDir, "dev-2.qcow2")); err != nil {
		t.Errorf("the new domain has no disk of its own: %v", err)
	}
	for _, call := range fake.Calls() {
		if len(call.Args) > 0 && call.Args[0] == "convert" {
			if target := call.Args[len(call.Args)-1]; target == theirs || target == otherDomain {
				t.Errorf("an import wrote over %s", target)
			}
		}
	}
}

func TestImportRefusesANameThatIsAPath(t *testing.T) {
	home := t.TempDir()
	previous := vmHome
	vmHome = func() string { return filepath.Join(home, "vms") }
	t.Cleanup(func() { vmHome = previous })
	disk := filepath.Join(t.TempDir(), "disk.qcow2")
	if err := os.WriteFile(disk, []byte("disk"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"../../escape", "..", "a/b"} {
		if err := (QEMUTarget{}).Import(types.InstanceRef{Backend: "qemu", Name: name}, disk, CreateOpts{}); err == nil {
			t.Errorf("qemu accepted the name %q", name)
		}
		if err := (LibvirtTarget{DiskDir: filepath.Join(home, "pool")}).Import(types.InstanceRef{Backend: "libvirt", Name: name}, disk, CreateOpts{}); err == nil {
			t.Errorf("libvirt accepted the name %q", name)
		}
	}
	if entries, _ := os.ReadDir(home); len(entries) != 0 {
		t.Errorf("something was written: %v", entries)
	}
}

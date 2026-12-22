package libvirt

// Tests for Client.Create (virt-install), the libvirt create cell the parity
// matrix ships. Create used to shell out via os/exec directly, bypassing the
// package runner, so no test could assert its argv; it now goes through the
// runner like every other virsh call.

import (
	"fmt"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/shell"
	"github.com/tuna-os/corral/pkg/types"
)

func TestCreateFromQCOWUsesImport(t *testing.T) {
	f := shell.NewFake()
	f.AddPrefixResponse("virt-install", "", nil)
	f.AddPrefixResponse("/fake/bin/qemu-img info", `{"format":"qcow2"}`, nil)
	SetRunner(f)
	defer SetRunner(shell.Real{})

	err := NewClient("qemu:///system").Create(types.CreateOpts{
		Name: "web", CPU: 4, Mem: "8G", QCOW: "/var/lib/libvirt/images/web.qcow2",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	call := f.LastCall()
	if call == nil || call.Name != "virt-install" {
		t.Fatalf("last call = %+v, want a virt-install invocation", call)
	}
	argv := strings.Join(call.Args, " ")
	for _, want := range []string{
		"--connect qemu:///system", "--name web", "--vcpus 4", "--memory 8192",
		"--import", "--disk path=/var/lib/libvirt/images/web.qcow2,driver.type=qcow2", "--noautoconsole",
	} {
		if !strings.Contains(argv, want) {
			t.Errorf("argv %q should contain %q", argv, want)
		}
	}
}

func TestCreateFromISOUsesCdrom(t *testing.T) {
	f := shell.NewFake()
	f.AddPrefixResponse("virt-install", "", nil)
	SetRunner(f)
	defer SetRunner(shell.Real{})

	// Zero CPU must fall back to 2, and Disk "20G" is a size, not a path.
	err := NewClient("qemu:///system").Create(types.CreateOpts{
		Name: "db", ISO: "/iso/debian.iso", Disk: "20G",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	argv := strings.Join(f.LastCall().Args, " ")
	for _, want := range []string{
		"--vcpus 2", "--cdrom /iso/debian.iso", "--disk size=20",
	} {
		if !strings.Contains(argv, want) {
			t.Errorf("argv %q should contain %q", argv, want)
		}
	}
}

func TestCreateWithoutSourceIsARefusal(t *testing.T) {
	f := shell.NewFake()
	SetRunner(f)
	defer SetRunner(shell.Real{})

	if err := NewClient("qemu:///system").Create(types.CreateOpts{Name: "web"}); err == nil {
		t.Fatal("expected a refusal when neither --iso nor --qcow is given")
	} else if !strings.Contains(err.Error(), "--iso or --qcow") {
		t.Errorf("refusal %q should name the missing source", err)
	}
	if len(f.Calls()) != 0 {
		t.Error("a refused create must not invoke virt-install")
	}
}

func TestCreateSurfacesVirtInstallOutput(t *testing.T) {
	f := shell.NewFake()
	f.AddPrefixResponse("virt-install", "ERROR: bad network", fmt.Errorf("exit status 1"))
	f.AddPrefixResponse("/fake/bin/qemu-img info", `{"format":"qcow2"}`, nil)
	SetRunner(f)
	defer SetRunner(shell.Real{})

	err := NewClient("qemu:///system").Create(types.CreateOpts{
		Name: "web", QCOW: "/img/web.qcow2",
	})
	if err == nil {
		t.Fatal("expected the virt-install failure")
	}
	if !strings.Contains(err.Error(), "bad network") {
		t.Errorf("error %q should carry the tool's output", err)
	}
}

const volumeXML = `<volume type='file'><target><path>/i/web</path><format type='%s'/></target>%s</volume>`

// An image that names another file, or whose format is not known, must not
// reach virt-install: the guest would read that other file.
func TestCreateFromQCOWChecksTheImage(t *testing.T) {
	const local, remote = "qemu:///system", "qemu+ssh://host/system"
	cases := []struct {
		name, uri, path string
		info, vol       string // answers of qemu-img info and vol-dumpxml; "" fails
		want            string // --disk value; "" means a refusal
	}{
		{"backing file", local, "/i/web", `{"format":"qcow2","backing-filename":"/etc/hostname"}`, "", ""},
		{"data file", local, "/i/web", `{"format":"qcow2","format-specific":{"data":{"data-file":"/x"}}}`, "", ""},
		{"raw keeps its format", local, "/i/web", `{"format":"raw"}`, "", "path=/i/web,driver.type=raw"},
		{"unreadable here, in a pool", local, "/i/web", "", fmt.Sprintf(volumeXML, "qcow2", ""), "path=/i/web,driver.type=qcow2"},
		{"unreadable here, in no pool", local, "/i/web", "", "", ""},
		{"remote image in a pool", remote, "/i/web", `{"format":"raw"}`, fmt.Sprintf(volumeXML, "qcow2", ""), "path=/i/web,driver.type=qcow2"},
		{"remote image with a backing file", remote, "/i/web", `{"format":"raw"}`,
			fmt.Sprintf(volumeXML, "qcow2", "<backingStore><path>/etc/hostname</path></backingStore>"), ""},
		{"remote image with a data file", remote, "/i/web", "", fmt.Sprintf(volumeXML, "qcow2", "<dataStore><path>/x</path></dataStore>"), ""},
		{"remote image with a data file feature", remote, "/i/web", "",
			`<volume><target><format type='qcow2'/><features><data_file/></features></target></volume>`, ""},
		{"remote vmdk", remote, "/i/web", "", fmt.Sprintf(volumeXML, "vmdk", ""), ""},
		{"path with a disk option", local, "/i/web,readonly=on", `{"format":"raw"}`, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := shell.NewFake()
			f.AddPrefixResponse("virt-install", "", nil)
			f.AddPrefixResponse("/fake/bin/qemu-img info", tc.info, failWhenEmpty(tc.info))
			f.AddPrefixResponse("virsh -c "+tc.uri+" vol-dumpxml", tc.vol, failWhenEmpty(tc.vol))
			SetRunner(f)
			defer SetRunner(shell.Real{})

			err := NewClient(tc.uri).Create(types.CreateOpts{Name: "web", QCOW: tc.path})
			call := f.LastCall()
			ran := call != nil && call.Name == "virt-install"
			if tc.want == "" {
				if err == nil || ran {
					t.Fatalf("err = %v, virt-install ran = %v; want a refusal before it", err, ran)
				}
				return
			}
			if err != nil || !ran {
				t.Fatalf("err = %v, virt-install ran = %v", err, ran)
			}
			if argv := strings.Join(call.Args, " "); !strings.Contains(argv, "--disk "+tc.want+" ") && !strings.HasSuffix(argv, "--disk "+tc.want) {
				t.Errorf("argv %q should contain --disk %s", argv, tc.want)
			}
		})
	}
}

func failWhenEmpty(s string) error {
	if s == "" {
		return fmt.Errorf("exit status 1")
	}
	return nil
}

func TestCreateFromISORefusesASizeWithOptions(t *testing.T) {
	f := shell.NewFake()
	SetRunner(f)
	defer SetRunner(shell.Real{})
	if err := NewClient("qemu:///system").Create(types.CreateOpts{Name: "db", ISO: "/iso/d.iso", Disk: "20,path=/etc/x"}); err == nil {
		t.Fatal("a size with a second disk option was accepted")
	}
	if len(f.Calls()) != 0 {
		t.Error("a refused create must not invoke virt-install")
	}
}

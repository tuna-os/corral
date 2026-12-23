package cmd

import (
	"slices"
	"testing"

	"github.com/tuna-os/corral/pkg/config"
)

func TestCreateModelSourceTypes_FollowTheBackend(t *testing.T) {
	cases := []struct {
		name    string
		backend string
		bootcOK bool
		want    []string
	}{
		{"qemu", "qemu", false, []string{"iso", "import"}},
		{"libvirt", "libvirt", false, []string{"iso", "import"}},
		{"incus", "incus", false, []string{"containerDisk", "import"}},
		{"kubevirt without bootc", "kubevirt", false, []string{"catalog", "containerDisk", "import", "iso", "windows", "pvc"}},
		{"kubevirt with bootc", "kubevirt", true, []string{"catalog", "containerDisk", "import", "iso", "bootc", "windows", "pvc"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := createModel{
				targets: []config.ContextConfig{{Name: "t", Backend: tc.backend}},
				bootcOK: tc.bootcOK,
			}
			if got := c.sourceTypes(); !slices.Equal(got, tc.want) {
				t.Fatalf("sourceTypes() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestCreateModelSourceTypes_NoTargetsMeansQemu(t *testing.T) {
	got := createModel{}.sourceTypes()
	if want := []string{"iso", "import"}; !slices.Equal(got, want) {
		t.Fatalf("sourceTypes() with no targets = %v, want %v", got, want)
	}
}

func TestCreateModelClampSourceType(t *testing.T) {
	// KubeVirt offers six source types, qemu two: an index valid for the first
	// must not outlive a switch to the second.
	c := createModel{targets: []config.ContextConfig{{Name: "t", Backend: "qemu"}}, stIdx: 5}
	c.clampSourceType()
	if c.stIdx != 0 {
		t.Fatalf("stIdx = %d after clamp, want 0", c.stIdx)
	}

	c.stIdx = 1
	c.clampSourceType()
	if c.stIdx != 1 {
		t.Fatalf("stIdx = %d, want an in-range index left alone", c.stIdx)
	}
}

func TestSourceLabelsCoverEveryKubeVirtSourceType(t *testing.T) {
	c := createModel{
		targets: []config.ContextConfig{{Name: "t", Backend: "kubevirt"}},
		bootcOK: true,
	}
	for _, st := range c.sourceTypes() {
		if sourceTypeLabel(st) == st {
			t.Errorf("sourceTypeLabel(%q) falls through to the raw id", st)
		}
		if st == "catalog" {
			// The catalog source is a picker, not a text field.
			continue
		}
		if sourceHint(st) == "" {
			t.Errorf("sourceHint(%q) is empty", st)
		}
		if sourceLabel(st) == sourceLabel("unknown") {
			t.Errorf("sourceLabel(%q) falls through to the generic label", st)
		}
	}
}

func TestSourceLabelsFallBackForUnknownTypes(t *testing.T) {
	if got := sourceTypeLabel("mystery"); got != "mystery" {
		t.Errorf("sourceTypeLabel(unknown) = %q, want the id echoed back", got)
	}
	if got := sourceLabel("mystery"); got != "Source       " {
		t.Errorf("sourceLabel(unknown) = %q", got)
	}
	if got := sourceHint("mystery"); got != "" {
		t.Errorf("sourceHint(unknown) = %q, want empty", got)
	}
}

func TestSourceLabelsAreTheSameWidth(t *testing.T) {
	// The form aligns its input column on this width.
	want := len(sourceLabel("unknown"))
	for _, st := range []string{"containerDisk", "import", "iso", "bootc", "windows", "pvc"} {
		if got := len(sourceLabel(st)); got != want {
			t.Errorf("len(sourceLabel(%q)) = %d, want %d", st, got, want)
		}
	}
}

func TestCreateValueOr(t *testing.T) {
	cases := []struct{ v, def, want string }{
		{"8G", "4G", "8G"},
		{"  8G  ", "4G", "8G"},
		{"", "4G", "4G"},
		{"   ", "4G", "4G"},
		{"", "", ""},
	}
	for _, tc := range cases {
		if got := createValueOr(tc.v, tc.def); got != tc.want {
			t.Errorf("createValueOr(%q, %q) = %q, want %q", tc.v, tc.def, got, tc.want)
		}
	}
}

// keepCreateVars restores the create flag variables when the test ends. Other
// tests read the flag defaults cobra left in them, and resetCreateVars (so any
// create from the TUI) clears them all.
func keepCreateVars(t *testing.T) {
	t.Helper()
	saved := struct {
		kubevirt, incus, force, start, waitSSH, ephemeral, lan, lanService bool
		firmware, mem, disk, iso, qcow                                     string
		cpu                                                                int
		containerDisk, image, imp, pvc, namespace, node                    string
		cloudInitPassword, cloudInit, instanceType, preference             string
		file, storageClass, bootc, ttl, nad, bridgeIface                   string
		kargs                                                              []string
		backend, context                                                   string
	}{
		createKubevirt, createIncus, createForce, createStart, createWaitSSH, createEphemeral, createLAN, createLANService,
		createFirmware, createMem, createDisk, createISO, createQCOW,
		createCPU,
		createContainerDisk, createImage, createImport, createPVC, createNamespace, createNode,
		createCloudInitPassword, createCloudInit, createInstanceType, createPreference,
		createFile, createStorageClass, createBootc, createTTL, createNetworkNAD, createBridgeIface,
		createKargs,
		rootBackend, rootContext,
	}
	t.Cleanup(func() {
		createKubevirt, createIncus, createForce, createStart, createWaitSSH, createEphemeral, createLAN, createLANService = saved.kubevirt, saved.incus, saved.force, saved.start, saved.waitSSH, saved.ephemeral, saved.lan, saved.lanService
		createFirmware, createMem, createDisk, createISO, createQCOW = saved.firmware, saved.mem, saved.disk, saved.iso, saved.qcow
		createCPU = saved.cpu
		createContainerDisk, createImage, createImport, createPVC, createNamespace, createNode = saved.containerDisk, saved.image, saved.imp, saved.pvc, saved.namespace, saved.node
		createCloudInitPassword, createCloudInit, createInstanceType, createPreference = saved.cloudInitPassword, saved.cloudInit, saved.instanceType, saved.preference
		createFile, createStorageClass, createBootc, createTTL, createNetworkNAD, createBridgeIface = saved.file, saved.storageClass, saved.bootc, saved.ttl, saved.nad, saved.bridgeIface
		createKargs = saved.kargs
		rootBackend, rootContext = saved.backend, saved.context
	})
}

func TestResetCreateVarsClearsEveryCreateLeftover(t *testing.T) {
	keepCreateVars(t)

	createKubevirt, createIncus, createForce = true, true, true
	createFirmware, createMem, createCPU, createDisk = "uefi", "8G", 4, "40G"
	createISO, createQCOW = "a.iso", "a.qcow2"
	createBootc, createKargs = "ghcr.io/tuna-os/yellowfin:gnome", []string{"quiet"}
	createCloudInitPassword, createCloudInit = "pw", "#cloud-config"

	resetCreateVars()

	if createKubevirt || createIncus || createForce {
		t.Errorf("bool vars survived: kubevirt=%v incus=%v force=%v", createKubevirt, createIncus, createForce)
	}
	for name, v := range map[string]string{
		"firmware": createFirmware, "mem": createMem, "disk": createDisk,
		"iso": createISO, "qcow": createQCOW, "bootc": createBootc,
		"cloud-init password": createCloudInitPassword, "cloud-init": createCloudInit,
	} {
		if v != "" {
			t.Errorf("%s survived reset: %q", name, v)
		}
	}
	if createCPU != 0 {
		t.Errorf("createCPU = %d, want 0", createCPU)
	}
	if createKargs != nil {
		t.Errorf("createKargs = %v, want nil", createKargs)
	}
}

func TestSelectedDoctorHint(t *testing.T) {
	old := rootContext
	t.Cleanup(func() { rootContext = old })

	rootContext = ""
	if got := selectedDoctorHint(); got != " (use --context NAME to inspect one target)" {
		t.Errorf("no context: %q", got)
	}
	rootContext = "  lab "
	if got := selectedDoctorHint(); got != " for lab" {
		t.Errorf("named context: %q", got)
	}
}

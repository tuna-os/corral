package kubevirt

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/shell"
)

func TestGenerateWindowsVM_KindAndAPIVersion(t *testing.T) {
	vm := GenerateWindowsVM("win11", "default", "8Gi", 4, false)
	if vm["kind"] != "VirtualMachine" {
		t.Errorf("kind = %v, want VirtualMachine", vm["kind"])
	}
	if vm["apiVersion"] != "kubevirt.io/v1" {
		t.Errorf("apiVersion = %v, want kubevirt.io/v1", vm["apiVersion"])
	}
}

func TestGenerateWindowsVM_Metadata(t *testing.T) {
	vm := GenerateWindowsVM("mywin", "myns", "8Gi", 4, false)
	meta, ok := vm["metadata"].(map[string]any)
	if !ok {
		t.Fatal("metadata is not a map")
	}
	if meta["name"] != "mywin" {
		t.Errorf("metadata.name = %v, want mywin", meta["name"])
	}
	if meta["namespace"] != "myns" {
		t.Errorf("metadata.namespace = %v, want myns", meta["namespace"])
	}
	labels, ok := meta["labels"].(map[string]any)
	if !ok {
		t.Fatal("metadata.labels is not a map")
	}
	if labels["corral.dev/os"] != "windows" {
		t.Errorf("labels[corral.dev/os] = %v, want windows", labels["corral.dev/os"])
	}
}

func TestGenerateWindowsVM_NotRunning(t *testing.T) {
	vm := GenerateWindowsVM("win11", "default", "4G", 2, false)
	spec, ok := vm["spec"].(map[string]any)
	if !ok {
		t.Fatal("spec is not a map")
	}
	if spec["running"] != false {
		t.Errorf("spec.running = %v, want false", spec["running"])
	}
}

func TestGenerateWindowsVM_MachineType(t *testing.T) {
	vm := GenerateWindowsVM("win11", "default", "8Gi", 4, false)
	domain := getNested(t, vm, "spec", "template", "spec", "domain").(map[string]any)
	machine := domain["machine"].(map[string]any)
	if machine["type"] != "q35" {
		t.Errorf("machine.type = %v, want q35", machine["type"])
	}
}

func TestGenerateWindowsVM_EFI(t *testing.T) {
	vm := GenerateWindowsVM("win11", "default", "8Gi", 4, false)
	firmware := getNested(t, vm, "spec", "template", "spec", "domain", "firmware").(map[string]any)
	bootloader := firmware["bootloader"].(map[string]any)
	efi := bootloader["efi"].(map[string]any)
	if efi["secureBoot"] != false {
		t.Errorf("secureBoot = %v, want false", efi["secureBoot"])
	}
}

func TestGenerateWindowsVM_HyperVEnlightenments(t *testing.T) {
	vm := GenerateWindowsVM("win11", "default", "8Gi", 4, false)
	features := getNested(t, vm, "spec", "template", "spec", "domain", "features").(map[string]any)
	hyperv, ok := features["hyperv"].(map[string]any)
	if !ok {
		t.Fatal("hyperv features missing")
	}
	required := []string{"relaxed", "vapic", "vpindex", "synic", "synictimer", "spinlocks", "frequencies", "ipi"}
	for _, r := range required {
		if _, exists := hyperv[r]; !exists {
			t.Errorf("missing hyperv.enlightenment %q", r)
		}
	}
	spinlocks, ok := hyperv["spinlocks"].(map[string]any)
	if ok && spinlocks["spinlocks"] != 8191 {
		t.Errorf("spinlocks.spinlocks = %v, want 8191", spinlocks["spinlocks"])
	}
}

func TestGenerateWindowsVM_ClockTimers(t *testing.T) {
	vm := GenerateWindowsVM("win11", "default", "8Gi", 4, false)
	clock := getNested(t, vm, "spec", "template", "spec", "domain", "clock").(map[string]any)
	timer, ok := clock["timer"].(map[string]any)
	if !ok {
		t.Fatal("clock.timer missing")
	}
	hpet, ok := timer["hpet"].(map[string]any)
	if ok && hpet["present"] != false {
		t.Errorf("hpet.present should be false")
	}
}

func TestGenerateWindowsVM_TPM(t *testing.T) {
	vm := GenerateWindowsVM("win11", "default", "8Gi", 4, false)
	devices := getNested(t, vm, "spec", "template", "spec", "domain", "devices").(map[string]any)
	if _, ok := devices["tpm"].(map[string]any); !ok {
		t.Fatal("tpm device missing (required for Windows 11)")
	}
}

func TestGenerateWindowsVM_Disks(t *testing.T) {
	vm := GenerateWindowsVM("win11", "default", "8Gi", 4, false)
	devices := getNested(t, vm, "spec", "template", "spec", "domain", "devices").(map[string]any)
	disks, ok := devices["disks"].([]map[string]any)
	if !ok {
		t.Fatal("disks is not a slice")
	}
	if len(disks) != 3 {
		t.Fatalf("expected 3 disks, got %d", len(disks))
	}

	// First disk: rootdisk (virtio, bootOrder 1)
	d0 := disks[0]
	if d0["name"] != "rootdisk" || d0["bootOrder"] != 1 {
		t.Errorf("first disk unexpected: %v", d0)
	}

	// Second disk: Windows ISO (sata, bootOrder 2)
	d1 := disks[1]
	if d1["name"] != "windows-iso" || d1["bootOrder"] != 2 {
		t.Errorf("second disk unexpected: %v", d1)
	}

	// Third disk: virtio drivers (cdrom)
	d2 := disks[2]
	if d2["name"] != "virtio-drivers" {
		t.Errorf("third disk unexpected: %v", d2)
	}
}

func TestGenerateWindowsVM_Volumes(t *testing.T) {
	vm := GenerateWindowsVM("win11", "default", "8Gi", 4, false)
	volumes := getNested(t, vm, "spec", "template", "spec", "volumes").([]map[string]any)
	if len(volumes) != 3 {
		t.Fatalf("expected 3 volumes, got %d", len(volumes))
	}

	v0 := volumes[0]
	if v0["name"] != "rootdisk" {
		t.Errorf("volume[0].name = %v, want rootdisk", v0["name"])
	}

	v2 := volumes[2]
	cd, ok := v2["containerDisk"].(map[string]any)
	if !ok {
		t.Fatal("volume[2] should be a containerDisk")
	}
	if cd["image"] != VirtioWinImage {
		t.Errorf("virtio-win image = %v, want %s", cd["image"], VirtioWinImage)
	}
}

func TestGenerateWindowsVM_NetworkInterface(t *testing.T) {
	vm := GenerateWindowsVM("win11", "default", "8Gi", 4, false)
	interfaces := getNested(t, vm, "spec", "template", "spec", "domain", "devices", "interfaces").([]map[string]any)
	if len(interfaces) != 1 {
		t.Fatalf("expected 1 interface, got %d", len(interfaces))
	}
	iface := interfaces[0]
	if iface["model"] != "e1000e" {
		t.Errorf("interface model = %v, want e1000e", iface["model"])
	}
}

func TestGenerateWindowsVM_InputDevice(t *testing.T) {
	vm := GenerateWindowsVM("win11", "default", "8Gi", 4, false)
	inputs := getNested(t, vm, "spec", "template", "spec", "domain", "devices", "inputs").([]map[string]any)
	if len(inputs) != 1 {
		t.Fatalf("expected 1 input device, got %d", len(inputs))
	}
	input := inputs[0]
	if input["type"] != "tablet" || input["bus"] != "usb" {
		t.Errorf("input device unexpected: %v", input)
	}
}

func TestGenerateWindowsVM_CPUHotplugSpec(t *testing.T) {
	// Windows 10/11 use at most 2 sockets (Home 1), so the vCPUs are cores.
	for _, n := range []int{4, 8} {
		vm := GenerateWindowsVM("win11", "default", "8Gi", n, false)
		cpu := getNested(t, vm, "spec", "template", "spec", "domain", "cpu")
		want := map[string]any{"sockets": 1, "cores": n, "threads": 1, "maxSockets": 2, "model": "host-passthrough"}
		if !reflect.DeepEqual(cpu, want) {
			t.Errorf("cpu = %v, want %v", cpu, want)
		}
	}
}

func TestGenerateWindowsVM_MemoryHotplugSpec(t *testing.T) {
	vm := GenerateWindowsVM("win11", "default", "8Gi", 4, false)
	domain := vm["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["domain"].(map[string]any)
	want := map[string]any{"guest": "8192Mi", "maxGuest": "32768Mi"}
	if !reflect.DeepEqual(domain["memory"], want) {
		t.Errorf("memory = %v, want %v", domain["memory"], want)
	}
	if res, ok := domain["resources"]; ok {
		t.Errorf("resources = %v, want none", res)
	}
}

func TestGenerateWindowsVM_JSONSerializable(t *testing.T) {
	vm := GenerateWindowsVM("win11", "default", "8Gi", 4, false)
	// Verify the manifest can be marshalled to JSON (no circular refs, etc.)
	data, err := json.Marshal(vm)
	if err != nil {
		t.Fatalf("JSON marshal failed: %v", err)
	}
	if len(data) < 500 {
		t.Errorf("JSON output too short (%d bytes), expected >= 500", len(data))
	}
	// Verify it round-trips
	var decoded map[string]any
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("JSON unmarshal failed: %v", err)
	}
	if decoded["kind"] != "VirtualMachine" {
		t.Errorf("round-trip kind = %v, want VirtualMachine", decoded["kind"])
	}
}

func TestGenerateWindowsVM_NetworkAndPod(t *testing.T) {
	vm := GenerateWindowsVM("win11", "default", "8Gi", 4, false)
	networks := getNested(t, vm, "spec", "template", "spec", "networks").([]map[string]any)
	if len(networks) != 1 {
		t.Fatalf("expected 1 network, got %d", len(networks))
	}
	net := networks[0]
	if net["name"] != "default" {
		t.Errorf("network name = %v, want default", net["name"])
	}
	pod, ok := net["pod"].(map[string]any)
	if !ok {
		t.Error("network should have pod section")
	}
	_ = pod
}

// ── Helper ───────────────────────────────────────────────────────────────────

func getNested(t *testing.T, m map[string]any, keys ...string) any {
	t.Helper()
	current := m
	for i, key := range keys {
		if i == len(keys)-1 {
			return current[key]
		}
		next, ok := current[key].(map[string]any)
		if !ok {
			t.Fatalf("key %q (path: %v) is not a map, got %T", key, keys[:i+1], current[key])
		}
		current = next
	}
	return nil
}

func TestGenerateWindowsVMWithISO_UsesGivenClaim(t *testing.T) {
	vm := GenerateWindowsVMWithISO("win11", "default", "8Gi", 4, false, "uploaded-win11")
	spec := vm["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
	for _, v := range spec["volumes"].([]map[string]any) {
		if v["name"] == "windows-iso" {
			if got := v["persistentVolumeClaim"].(map[string]any)["claimName"]; got != "uploaded-win11" {
				t.Errorf("windows-iso claimName = %v, want uploaded-win11", got)
			}
			return
		}
	}
	t.Fatal("no windows-iso volume")
}

func TestCreateWindowsVMFromPVC_NoISODataVolume(t *testing.T) {
	fake := shell.NewFake()
	fake.AddPrefixResponse("kubectl", "", nil)
	SetApplyRunner(fake)
	SetPackageRunner(fake)
	t.Cleanup(func() {
		SetApplyRunner(shell.Real{})
		SetPackageRunner(shell.Real{})
	})

	if _, err := (Kube{}).CreateWindowsVMFromPVC("win11", "vms", "uploaded-win11", "64Gi", "8Gi", 4, false); err != nil {
		t.Fatal(err)
	}
	sawVM := false
	for _, c := range fake.Calls() {
		if strings.Contains(c.Stdin, `"kind":"DataVolume"`) && strings.Contains(c.Stdin, "win11-iso") {
			t.Error("an ISO DataVolume was created for an existing ISO PVC")
		}
		if strings.Contains(c.Stdin, `"kind":"VirtualMachine"`) {
			sawVM = true
			if !strings.Contains(c.Stdin, `"claimName":"uploaded-win11"`) || strings.Contains(c.Stdin, "win11-iso") {
				t.Errorf("VM does not point at the existing PVC: %s", c.Stdin)
			}
		}
	}
	if !sawVM {
		t.Error("no VM applied")
	}
}

// A finished disk needs the TPM and the devices, and nothing for Setup.
func TestCreateWindowsVM_FinishedDisk(t *testing.T) {
	fake := shell.NewFake()
	fake.AddPrefixResponse("kubectl", "", nil)
	k := Kube{pkg: fake, apply: fake}
	const image = "docker://registry.example.com/win@sha256:1"
	if _, err := k.CreateWindowsVMWithOptions(WindowsOptions{Name: "win", Namespace: "vms", Import: image}); err != nil {
		t.Fatal(err)
	}
	var disk, vm string
	for _, c := range fake.Calls() {
		switch {
		case strings.Contains(c.Stdin, `"kind":"DataVolume"`):
			disk += c.Stdin
		case strings.Contains(c.Stdin, `"kind":"VirtualMachine"`):
			vm = c.Stdin
		}
	}
	if !strings.Contains(disk, `"name":"win-disk"`) || !strings.Contains(disk, image) || strings.Contains(disk, "win-iso") {
		t.Errorf("the disk: %s", disk)
	}
	if !strings.Contains(vm, `"tpm":{}`) || !strings.Contains(vm, `"claimName":"win-disk"`) || strings.Contains(vm, "cdrom") {
		t.Errorf("the VM: %s", vm)
	}
	for _, o := range []WindowsOptions{{ISO: "https://example.com/w.iso"}, {ISOPVC: "iso"}, {Unattended: true}, {VirtioImage: "x"}} {
		o.Name, o.Import = "win", image
		before := len(fake.Calls())
		if _, err := k.CreateWindowsVMWithOptions(o); err == nil || len(fake.Calls()) != before {
			t.Errorf("%+v: err = %v, and %d calls", o, err, len(fake.Calls())-before)
		}
	}
}

// The VM records the user's ISO PVC so a delete and GC leave it alone; a VM
// that imports its own ISO records nothing.
func TestCreateWindowsVM_RecordsTheExternalISOPVC(t *testing.T) {
	for _, tc := range []struct {
		pvc  string
		want bool
	}{{"win11-iso", true}, {"", false}} {
		fake := shell.NewFake()
		fake.AddPrefixResponse("kubectl", "", nil)
		SetApplyRunner(fake)
		SetPackageRunner(fake)
		t.Cleanup(func() {
			SetApplyRunner(shell.Real{})
			SetPackageRunner(shell.Real{})
		})
		var err error
		if tc.pvc != "" {
			_, err = (Kube{}).CreateWindowsVMFromPVC("win11", "vms", tc.pvc, "", "", 0, false)
		} else {
			_, err = (Kube{}).CreateWindowsVM("win11", "vms", "https://example.com/w.iso", "", "", 0, false)
		}
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range fake.Calls() {
			if !strings.Contains(c.Stdin, `"kind":"VirtualMachine"`) {
				continue
			}
			got := strings.Contains(c.Stdin, `"`+ExternalISOAnnotation+`":"`+tc.pvc+`"`)
			if got != tc.want {
				t.Errorf("pvc=%q: annotation present = %v, want %v: %s", tc.pvc, got, tc.want, c.Stdin)
			}
		}
	}
}

func TestCreateWindowsVMFromPVC_RequiresPVC(t *testing.T) {
	if _, err := (Kube{}).CreateWindowsVMFromPVC("win11", "vms", "", "64Gi", "8Gi", 4, false); err == nil {
		t.Error("expected an error for an empty PVC name")
	}
}

func TestGenerateWindowsVMWithOptions_CustomVirtioImage(t *testing.T) {
	custom := "quay.io/kubevirt/virtio-container-disk:v1.10.0"
	for _, tc := range []struct {
		name  string
		image string
		want  string
	}{
		{"custom", custom, custom},
		{"blank defaults to VirtioWinImage", "", VirtioWinImage},
		{"whitespace defaults to VirtioWinImage", "   ", VirtioWinImage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vm := GenerateWindowsVMWithOptions(WindowsOptions{
				Name:        "win11",
				Namespace:   "default",
				Mem:         "8Gi",
				CPU:         4,
				VirtioImage: tc.image,
			})
			volumes := getNested(t, vm, "spec", "template", "spec", "volumes").([]map[string]any)
			var got string
			for _, v := range volumes {
				if v["name"] == "virtio-drivers" {
					got = v["containerDisk"].(map[string]any)["image"].(string)
				}
			}
			if got != tc.want {
				t.Errorf("virtio-drivers image = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCreateWindowsVMWithOptions_CustomVirtioImage(t *testing.T) {
	custom := "quay.io/kubevirt/virtio-container-disk:v1.9.1"
	for _, tc := range []struct {
		name string
		opts WindowsOptions
		want string
	}{
		{
			name: "iso url with custom virtio",
			opts: WindowsOptions{Name: "win11", Namespace: "vms", ISO: "https://example.com/w.iso", VirtioImage: custom},
			want: custom,
		},
		{
			name: "iso pvc with default virtio",
			opts: WindowsOptions{Name: "win11", Namespace: "vms", ISOPVC: "win-iso"},
			want: VirtioWinImage,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := shell.NewFake()
			fake.AddPrefixResponse("kubectl", "", nil)
			SetApplyRunner(fake)
			SetPackageRunner(fake)
			t.Cleanup(func() {
				SetApplyRunner(shell.Real{})
				SetPackageRunner(shell.Real{})
			})

			if _, err := CreateWindowsVMWithOptionsInContext(tc.opts, ""); err != nil {
				t.Fatalf("CreateWindowsVMWithOptionsInContext: %v", err)
			}
			sawVM := false
			for _, c := range fake.Calls() {
				if !strings.Contains(c.Stdin, `"kind":"VirtualMachine"`) {
					continue
				}
				sawVM = true
				if !strings.Contains(c.Stdin, `"image":"`+tc.want+`"`) {
					t.Errorf("VM manifest missing virtio image %q: %s", tc.want, c.Stdin)
				}
			}
			if !sawVM {
				t.Fatal("no VM applied")
			}
		})
	}
}

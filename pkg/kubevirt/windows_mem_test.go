package kubevirt

import (
	"reflect"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/shell"
)

func TestGenerateWindowsVM_MemoryQuantities(t *testing.T) {
	// mem is a Kubernetes quantity: G is decimal, a bare number is bytes.
	for mem, want := range map[string]string{
		"8Gi":        "8192Mi",
		"8.5Gi":      "8704Mi",
		"1Ti":        "1048576Mi",
		"0.5Ti":      "524288Mi",
		"8388608Ki":  "8192Mi",
		"8589934592": "8192Mi",
		"8589934e3":  "8192Mi",
		"6144Mi":     "6144Mi",
		// KubeVirt wants a multiple of 2Mi, so sizes round up to one.
		"1Gi":    "1024Mi",
		"4G":     "3816Mi",
		"4Gi":    "4096Mi",
		"6G":     "5724Mi",
		"8G":     "7630Mi",
		"4097Mi": "4098Mi",
	} {
		vm := GenerateWindowsVM("win11", "default", mem, 4, false)
		got := getNested(t, vm, "spec", "template", "spec", "domain", "memory").(map[string]any)
		if got["guest"] != want {
			t.Errorf("mem %q: guest = %v, want %s", mem, got["guest"], want)
		}
	}
}

func TestGenerateWindowsVM_InvalidMemoryIsLeftForTheAPIToReject(t *testing.T) {
	vm := GenerateWindowsVM("win11", "default", "abc", 4, false)
	got := getNested(t, vm, "spec", "template", "spec", "domain", "memory")
	if want := map[string]any{"guest": "abc"}; !reflect.DeepEqual(got, want) {
		t.Errorf("memory = %v, want %v", got, want)
	}
}

func TestCreateWindowsVM_RejectsBadSizesBeforeApplying(t *testing.T) {
	for _, tc := range []struct {
		mem  string
		cpu  int
		want string
	}{
		{"abc", 4, "memory"},
		{"8GiB", 4, "memory"},
		{"-8Gi", 4, "memory"},
		{"0", 4, "memory"},
		{"4096", 4, "memory"}, // 4096 bytes
		{"512Mi", 4, "memory"},
		{"1G", 4, "memory"}, // 954Mi
		{"1e999999999", 4, "memory"},
		{"100000000Ei", 4, "memory"},
		{"8Gi", -1, "cpu"},
	} {
		f := shell.NewFake()
		_, err := Kube{pkg: f, apply: f}.CreateWindowsVMFromPVC("win11", "default", "iso", "64Gi", tc.mem, tc.cpu, false)
		if err == nil || !strings.Contains(err.Error(), "invalid "+tc.want) {
			t.Errorf("mem %q cpu %d: err = %v, want invalid %s", tc.mem, tc.cpu, err, tc.want)
		}
		if calls := f.Calls(); len(calls) != 0 {
			t.Errorf("mem %q cpu %d: reached the cluster: %v", tc.mem, tc.cpu, calls)
		}
	}
}

// A scale must not move a Windows VM to one socket per vCPU.
func TestClient_Scale_WindowsKeepsCores(t *testing.T) {
	const cores = `{"sockets":1,"cores":4,"threads":1,"maxSockets":2}`
	const oneCore = `{"sockets":1,"cores":1,"threads":1,"maxSockets":2}`
	// What an earlier scale left behind: one socket per vCPU.
	const socketed = `{"sockets":4,"cores":1,"threads":1,"maxSockets":16}`
	for _, tc := range []struct {
		name, cpu string
		vcpus     int
		want      string
		restart   bool
	}{
		{"offline", cores, 8, `"cpu":{"cores":8,"maxSockets":2,"model":"host-passthrough","sockets":1,"threads":1}`, true},
		{"live second socket", oneCore, 2, `"cpu":{"sockets":2}`, false},
		{"past two sockets", oneCore, 4, `"cores":4,`, true},
		{"already socketed", socketed, 8, `"cores":8,`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, r := newFeaturesFake(t)
			r.AddResponseKV("kubectl", []string{"get", "vm", "web", "-n", "tailvm", "-o", "json"},
				`{"metadata":{"labels":{"corral.dev/os":"windows"}},"spec":{"running":true,"template":{"spec":{"domain":{"cpu":`+tc.cpu+`}}}}}`, nil)
			r.AddResponseKV("kubectl", []string{"get", "vmis", "-A", "-o", "json"}, migratableVMIsJSON, nil)
			r.AddResponseKV("kubectl", []string{"get", "nodes", "-o", "json"}, sameVendorNodesJSON, nil)
			r.AddResponseKV("/fake/bin/virtctl", []string{"stop", "web", "-n", "tailvm"}, "", nil)
			r.AddResponseKV("/fake/bin/virtctl", []string{"start", "web", "-n", "tailvm"}, "", nil)
			r.AddPrefixResponse("kubectl patch vm web -n tailvm --type merge -p", "patched", nil)

			if err := c.ScaleCPU("web", tc.vcpus); err != nil {
				t.Fatalf("ScaleCPU: %v", err)
			}
			var all string
			restarted := false
			for _, call := range r.Calls() {
				all += strings.Join(call.Args, " ") + "\n"
				restarted = restarted || call.Name == "/fake/bin/virtctl"
			}
			if !strings.Contains(all, tc.want) {
				t.Errorf("calls lack %s:\n%s", tc.want, all)
			}
			if restarted != tc.restart {
				t.Errorf("restarted = %v, want %v", restarted, tc.restart)
			}
		})
	}
}

// KubeVirt rejects the same sizes on a scale, which would leave the VM stopped.
func TestClient_Scale_WindowsMemory(t *testing.T) {
	for _, tc := range []struct {
		mem, want string // want "" is a refusal
	}{
		{"4097Mi", `"guest":"4098Mi","maxGuest":"16392Mi"`},
		{"1Gi", `"guest":"1024Mi"`},
		{"512Mi", ""},
	} {
		t.Run(tc.mem, func(t *testing.T) {
			c, r := newFeaturesFake(t)
			r.AddResponseKV("kubectl", []string{"get", "vm", "web", "-n", "tailvm", "-o", "json"},
				`{"metadata":{"labels":{"corral.dev/os":"windows"}},"spec":{"running":false}}`, nil)
			r.AddPrefixResponse("kubectl patch vm web -n tailvm --type merge -p", "patched", nil)

			err := c.ScaleMemory("web", tc.mem)
			var all string
			for _, call := range r.Calls() {
				all += strings.Join(call.Args, " ") + "\n"
			}
			if tc.want == "" {
				if err == nil || !strings.Contains(err.Error(), "1Gi") || strings.Contains(all, "patch") {
					t.Errorf("err = %v, want a refusal before any patch:\n%s", err, all)
				}
				return
			}
			if err != nil || !strings.Contains(all, tc.want) {
				t.Errorf("err = %v, calls lack %s:\n%s", err, tc.want, all)
			}
		})
	}
}

// The live path patches guest alone.
func TestClient_Scale_WindowsMemoryLive(t *testing.T) {
	c, r := newFeaturesFake(t)
	r.AddResponseKV("kubectl", []string{"get", "vm", "web", "-n", "tailvm", "-o", "json"},
		`{"metadata":{"labels":{"corral.dev/os":"windows"}},"spec":{"running":true,"template":{"spec":{"domain":{"memory":{"guest":"4096Mi","maxGuest":"16384Mi"}}}}}}`, nil)
	r.AddResponseKV("kubectl", []string{"get", "vmis", "-A", "-o", "json"}, migratableVMIsJSON, nil)
	r.AddResponseKV("kubectl", []string{"get", "nodes", "-o", "json"}, sameVendorNodesJSON, nil)
	r.AddPrefixResponse("kubectl patch vm web -n tailvm --type merge -p", "patched", nil)

	if err := c.ScaleMemory("web", "6145Mi"); err != nil {
		t.Fatalf("ScaleMemory: %v", err)
	}
	var all string
	for _, call := range r.Calls() {
		all += strings.Join(call.Args, " ") + "\n"
	}
	if !strings.Contains(all, `"memory":{"guest":"6146Mi"}`) {
		t.Errorf("calls lack the aligned guest:\n%s", all)
	}
}

package create

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/config"
	"github.com/tuna-os/corral/pkg/incus"
	"github.com/tuna-os/corral/pkg/kubevirt"
	"github.com/tuna-os/corral/pkg/lima"
	"github.com/tuna-os/corral/pkg/shell"
	"github.com/tuna-os/corral/pkg/types"
)

func isolateConfig(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("CORRAL_DEFAULT_BACKEND", "qemu")
}

func TestBackendSelection(t *testing.T) {
	sentinel := errors.New("selected backend")
	for _, tt := range []struct {
		name string
		opts Options
		want string
	}{
		{"default", Options{}, "qemu"},
		{"backend override", Options{Backend: "libvirt"}, "libvirt"},
		{"context", Options{Context: "remote"}, "incus"},
		{"backend beats context", Options{Backend: "libvirt", Context: "remote"}, "libvirt"},
		{"incus flag", Options{Backend: "libvirt", Incus: true}, "incus"},
		{"kubevirt flag wins", Options{Incus: true, Kubevirt: true}, "kubevirt"},
		{"container source", Options{Values: lima.Values{ContainerDisk: "image"}}, "kubevirt"},
		{"import source", Options{Values: lima.Values{Import: "disk"}}, "kubevirt"},
		{"pvc source", Options{PVC: "disk"}, "kubevirt"},
		{"incus source", Options{Incus: true, Values: lima.Values{Image: "images:ubuntu"}}, "incus"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			isolateConfig(t)
			if err := config.AddContext(config.ContextConfig{Name: "remote", Backend: "incus", Context: "remote"}); err != nil {
				t.Fatal(err)
			}
			svc := NewService(nil, nil)
			got := ""
			svc.QEMUCreate = func(types.CreateOpts) error { got = "qemu"; return sentinel }
			svc.LibvirtCreate = func(types.CreateOpts) error { got = "libvirt"; return sentinel }
			svc.KubevirtCreate = func(types.CreateOpts) error { got = "kubevirt"; return sentinel }
			svc.IncusCreate = func(incus.CreateOpts) error { got = "incus"; return sentinel }
			if err := svc.Execute("vm", tt.opts); !errors.Is(err, sentinel) || got != tt.want {
				t.Fatalf("selected %q, err %v; want %q", got, err, tt.want)
			}
		})
	}
}

func TestValidationPrecedesCreation(t *testing.T) {
	for _, tt := range []struct {
		opts Options
		want string
	}{
		{Options{Kargs: []string{"a=1"}}, "--karg needs --bootc"},
		{Options{Values: lima.Values{Bootc: "image"}, Kargs: []string{"two words"}}, "not one kernel argument"},
		{Options{IsolateEmulator: true}, "--dedicated-cpus"},
		{Options{DedicatedCPUs: true, InstanceType: "sized"}, "--instancetype"},
		{Options{Tags: []string{"bad tag=value"}}, "tag"},
		{Options{Backend: "qemu", DedicatedCPUs: true}, "KubeVirt backend only"},
	} {
		t.Run(tt.want, func(t *testing.T) {
			isolateConfig(t)
			svc := NewService(nil, nil)
			svc.QEMUCreate = func(types.CreateOpts) error { t.Fatal("creation before validation"); return nil }
			if err := svc.Execute("vm", tt.opts); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestExistingInstanceAndForce(t *testing.T) {
	isolateConfig(t)
	svc := NewService(func(string) string { return "incus" }, nil)
	called := false
	svc.QEMUCreate = func(types.CreateOpts) error { called = true; return nil }
	if err := svc.Execute("vm", Options{}); err == nil || !strings.Contains(err.Error(), "already exists (backend: incus)") || called {
		t.Fatalf("collision: %v, created=%v", err, called)
	}
	if err := svc.Execute("vm", Options{Force: true}); err != nil || !called {
		t.Fatalf("force: %v, created=%v", err, called)
	}
}

func TestLimaRequestDoesNotLeak(t *testing.T) {
	isolateConfig(t)
	path := filepath.Join(t.TempDir(), "vm.yaml")
	if err := os.WriteFile(path, []byte("cpus: 6\nmemory: 16GiB\nimages:\n  - location: disk.raw\n"), 0600); err != nil {
		t.Fatal(err)
	}
	svc := NewService(nil, nil)
	sentinel := errors.New("created")
	svc.KubevirtCreate = func(opts types.CreateOpts) error {
		if opts.Name != "vm" || opts.CPU != 6 || opts.Mem != "16G" || opts.ImportURL != "disk.raw" {
			t.Fatalf("translated options: %+v", opts)
		}
		return sentinel
	}
	opts := Options{File: path, Values: lima.Values{CPU: 2, Mem: "4G"}}
	if err := svc.Execute("vm", opts); !errors.Is(err, sentinel) {
		t.Fatal(err)
	}
	if opts.CPU != 2 || opts.Mem != "4G" || opts.Kubevirt || opts.Import != "" {
		t.Fatalf("request mutated: %+v", opts)
	}
	called := false
	svc.QEMUCreate = func(types.CreateOpts) error { called = true; return nil }
	if err := svc.Execute("next", Options{}); err != nil || !called {
		t.Fatalf("previous request leaked: %v", err)
	}
}

func TestCreateContextUsesBackendDefaultsAndExplicitTargets(t *testing.T) {
	for _, tc := range []struct {
		backend string
		env     string
		read    func() string
	}{
		{"kubevirt", "CORRAL_KUBE_CONTEXT", config.KubeContext},
		{"incus", "CORRAL_INCUS_REMOTE", config.IncusRemote},
		{"libvirt", "CORRAL_LIBVIRT_URI", config.LibvirtURI},
	} {
		t.Run(tc.backend, func(t *testing.T) {
			isolateConfig(t)
			target := config.ContextConfig{Name: "selected-alias", Backend: tc.backend, Context: "selected-target"}
			if err := config.AddContext(target); err != nil {
				t.Fatal(err)
			}
			t.Setenv("CORRAL_KUBE_CONTEXT", "")
			t.Setenv("CORRAL_INCUS_REMOTE", "")
			t.Setenv("CORRAL_LIBVIRT_URI", "")
			t.Setenv("KUBECONFIG", filepath.Join(t.TempDir(), "absent"))
			if err := config.SetDefaultContext(target.Name); err != nil {
				t.Fatal(err)
			}
			r := request{}
			if got := r.createContext(tc.read); got != target.Context {
				t.Fatalf("selected backend default = %q, want %q", got, target.Context)
			}
			t.Setenv(tc.env, "environment-target")
			if got := r.createContext(tc.read); got != "environment-target" {
				t.Fatalf("environment backend default = %q, want environment-target", got)
			}
			for _, explicit := range []string{target.Name, "raw-target", "local"} {
				r.Context = explicit
				want := explicit
				if explicit == target.Name {
					want = target.Context
				} else if explicit == "local" {
					want = ""
				}
				got := r.createContext(func() string {
					t.Fatal("explicit context evaluated the backend default")
					return ""
				})
				if got != want {
					t.Fatalf("explicit context %q = %q, want %q", explicit, got, want)
				}
			}
		})
	}
}

type fakeCreateRegistry struct {
	entries map[types.InstanceRef]types.RegistryEntry
}

func (f *fakeCreateRegistry) SetRef(ref types.InstanceRef, entry types.RegistryEntry) error {
	if f.entries == nil {
		f.entries = map[types.InstanceRef]types.RegistryEntry{}
	}
	f.entries[ref] = entry
	return nil
}

func TestCreateFromTemplate_ValidationAndExecution(t *testing.T) {
	t.Run("rejects conflicting source flags", func(t *testing.T) {
		for _, opts := range []Options{
			{Template: "golden", Values: lima.Values{Image: "fedora"}},
			{Template: "golden", Values: lima.Values{ContainerDisk: "quay.io/a:b"}},
			{Template: "golden", Values: lima.Values{Import: "https://example.com/a.qcow2"}},
			{Template: "golden", Values: lima.Values{ISO: "https://example.com/a.iso"}},
			{Template: "golden", PVC: "disk-1"},
			{Template: "golden", Values: lima.Values{Bootc: "ghcr.io/a/b:1"}},
			{Template: "golden", QCOW: "./disk.qcow2"},
		} {
			isolateConfig(t)
			svc := NewService(nil, nil)
			svc.KubevirtCreate = func(types.CreateOpts) error { t.Fatal("unexpected KubevirtCreate"); return nil }
			if err := svc.Execute("vm", opts); err == nil || !strings.Contains(err.Error(), "--template") {
				t.Errorf("opts %+v: err = %v, want --template conflict error", opts, err)
			}
		}
	})

	t.Run("rejects non-kubevirt backend", func(t *testing.T) {
		for _, opts := range []Options{
			{Backend: "qemu", Template: "golden"},
			{Incus: true, Template: "golden"},
			{Backend: "libvirt", Template: "golden"},
		} {
			isolateConfig(t)
			svc := NewService(nil, nil)
			if err := svc.Execute("vm", opts); err == nil || !strings.Contains(err.Error(), "KubeVirt backend only") {
				t.Errorf("opts %+v: err = %v, want KubeVirt backend only error", opts, err)
			}
		}
	})

	t.Run("clones template, applies proxy, and saves registry", func(t *testing.T) {
		isolateConfig(t)
		fake := shell.NewFake()
		fake.AddResponseKV("kubectl", []string{"apply", "-f", "-"}, "applied", nil)
		fake.AddResponseKV("kubectl", []string{"get", "ingressclass", "tailscale"}, "tailscale", nil)
		// EnsureVMAbsent runs through the client runner; an empty answer means the VM is absent.
		fake.AddResponseKV("kubectl", []string{"get", "vm", "--ignore-not-found", "-o", "name", "-n", "vms", "vm-from-tmpl"}, "", nil)
		kubevirt.SetApplyRunner(fake)
		kubevirt.SetPackageRunner(fake)
		kubevirt.SetDefaultRunner(fake)
		t.Cleanup(func() {
			kubevirt.SetApplyRunner(shell.Real{})
			kubevirt.SetPackageRunner(shell.Real{})
			kubevirt.SetDefaultRunner(nil)
		})

		reg := &fakeCreateRegistry{}
		svc := NewService(nil, reg)
		if err := svc.Execute("vm-from-tmpl", Options{Template: "win11-golden", Namespace: "vms"}); err != nil {
			t.Fatalf("Execute: %v", err)
		}

		sawClone, sawProxy := false, false
		for _, c := range fake.Calls() {
			if len(c.Args) > 0 && c.Args[0] == "apply" {
				if strings.Contains(c.Stdin, `"kind":"VirtualMachineClone"`) &&
					strings.Contains(c.Stdin, `"name":"win11-golden"`) &&
					strings.Contains(c.Stdin, `"name":"vm-from-tmpl"`) {
					sawClone = true
				}
				if strings.Contains(c.Stdin, "vm-from-tmpl-proxy") {
					sawProxy = true
				}
			}
		}
		if !sawClone {
			t.Error("expected VirtualMachineClone manifest to be applied")
		}
		if !sawProxy {
			t.Error("expected ApplyProxy to expose the cloned VM")
		}
		if len(reg.entries) != 1 {
			t.Errorf("registry entries = %v, want 1 entry", reg.entries)
		}
	})
}

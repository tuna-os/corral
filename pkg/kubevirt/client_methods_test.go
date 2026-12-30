package kubevirt

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/shell"
)

func newFakeClient() (*Client, *shell.Fake) {
	r := shell.NewFake()
	// Always succeed at looking up virtctl
	r.AddResponseKV("virtctl", nil, "", nil)
	// Also set package-level runners for functions that shell out directly
	SetDefaultRunner(r)
	SetPackageRunner(r)
	return NewClientWithRunner("tailvm", r), r
}

// ── VM lifecycle ──────────────────────────────────────────────────

func TestClient_VMExists_True(t *testing.T) {
	c, r := newFakeClient()
	r.AddResponseKV("kubectl", []string{"get", "vm", "testvm", "-n", "tailvm", "-o", "name"}, "vm.kubevirt.io/testvm", nil)

	if !c.VMExists("testvm") {
		t.Error("VMExists should return true")
	}
}

func TestClient_VMExists_False(t *testing.T) {
	c, r := newFakeClient()
	r.AddResponseKV("kubectl", []string{"get", "vm", "testvm", "-n", "tailvm", "-o", "name"}, "", errSimulated)

	if c.VMExists("testvm") {
		t.Error("VMExists should return false")
	}
}

func TestClient_StartVM(t *testing.T) {
	c, r := newFakeClient()
	r.AddResponseKV("/fake/bin/virtctl", []string{"start", "testvm", "-n", "tailvm"}, "", nil)

	if err := c.StartVM("testvm"); err != nil {
		t.Fatalf("StartVM: %v", err)
	}
}

func TestClient_StartVM_Error(t *testing.T) {
	c, r := newFakeClient()
	r.AddResponseKV("/fake/bin/virtctl", []string{"start", "testvm", "-n", "tailvm"}, "", errSimulated)

	if err := c.StartVM("testvm"); err == nil {
		t.Error("StartVM should return error")
	}
}

func TestClient_StopVM(t *testing.T) {
	c, r := newFakeClient()
	r.AddResponseKV("/fake/bin/virtctl", []string{"stop", "testvm", "-n", "tailvm"}, "", nil)

	if err := c.StopVM("testvm"); err != nil {
		t.Fatalf("StopVM: %v", err)
	}
}

// DeleteVM is PurgeVM without the report: it deletes the same objects and
// returns the same error.
func TestClient_DeleteVM(t *testing.T) {
	c, r := newFakeClient()
	r.AddPrefixResponse("kubectl delete", "", nil)
	r.AddPrefixResponse("kubectl get", "", nil)
	if err := c.DeleteVM("testvm"); err != nil {
		t.Fatalf("DeleteVM: %v", err)
	}
	if !hasMutation(mutations(r), "kubectl delete vm testvm -n tailvm") {
		t.Errorf("DeleteVM did not delete the VM; calls %v", r.Calls())
	}

	r.AddResponseKV("kubectl", []string{"delete", "vm", "testvm", "-n", "tailvm", "--ignore-not-found", "--wait=false", "-o", "name"},
		"Error from server (Forbidden)", errors.New("exit status 1"))
	if err := c.DeleteVM("testvm"); err == nil || !strings.Contains(err.Error(), "Forbidden") {
		t.Errorf("DeleteVM err = %v, want the kubectl failure", err)
	}
}

func TestClient_VMInfo(t *testing.T) {
	c, r := newFakeClient()
	r.AddResponseKV("kubectl", []string{"get", "vm", "testvm", "-n", "tailvm", "-o", "json"}, `{"metadata":{"name":"testvm"}}`, nil)

	data, err := c.VMInfo("testvm")
	if err != nil {
		t.Fatalf("VMInfo: %v", err)
	}
	var obj map[string]any
	if err := json.Unmarshal(data, &obj); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
}

func TestClient_ListVMs(t *testing.T) {
	c, r := newFakeClient()
	SetPackageRunner(r)
	r.AddResponseKV("kubectl", []string{"get", "vms", "-A", "-o", "json"}, `{"items":[]}`, nil)
	r.AddResponseKV("kubectl", []string{"get", "vmis", "-A", "-o", "json"}, `{"items":[]}`, nil)

	vms, err := c.ListVMs()
	if err != nil {
		t.Fatalf("ListVMs: %v", err)
	}
	if vms == nil {
		t.Log("ListVMs returned nil for empty cluster (acceptable — callers normalize)")
		return
	}
}

func TestClient_ListVMs_WithVMs(t *testing.T) {
	c, r := newFakeClient()
	SetPackageRunner(r)
	r.AddResponseKV("kubectl", []string{"get", "vms", "-A", "-o", "json"}, `{"items":[
		{"metadata":{"name":"vm1","namespace":"tailvm"},"spec":{"template":{"spec":{"domain":{"cpu":{"sockets":2},"resources":{"requests":{"memory":"4Gi"}}}}}},"status":{"printableStatus":"Running","ready":true}}
	]}`, nil)
	r.AddResponseKV("kubectl", []string{"get", "vmis", "-A", "-o", "json"}, `{"items":[
		{"metadata":{"name":"vm1","namespace":"tailvm","annotations":{"corral.dev/display":"hook-sidecar-0"}},"status":{"nodeName":"karnataka","interfaces":[{"ipAddress":"10.0.0.1"}]}}
	]}`, nil)
	// nodeVendors uses runPkg which uses the package runner
	r.AddResponseKV("kubectl", []string{"get", "nodes", "-o", "json"}, `{"items":[{"metadata":{"name":"karnataka","labels":{}},"status":{"nodeInfo":{"architecture":"amd64"}}}]}`, nil)

	vms, err := c.ListVMs()
	if err != nil {
		t.Fatalf("ListVMs: %v", err)
	}
	if len(vms) != 1 {
		t.Fatalf("expected 1 VM, got %d", len(vms))
	}
	if vms[0].Name != "vm1" {
		t.Errorf("name = %q, want vm1", vms[0].Name)
	}
	if !vms[0].IntegratedDisplay {
		t.Error("the integrated display is not in the list")
	}
}

// ── KubeVirt actions ─────────────────────────────────────────────

func TestClient_RestartVM(t *testing.T) {
	c, r := newFakeClient()
	r.AddResponseKV("/fake/bin/virtctl", []string{"restart", "testvm", "-n", "tailvm"}, "", nil)

	if err := c.RestartVM("testvm"); err != nil {
		t.Fatalf("RestartVM: %v", err)
	}
}

func TestClient_PauseVM(t *testing.T) {
	c, r := newFakeClient()
	r.AddResponseKV("/fake/bin/virtctl", []string{"pause", "vm", "testvm", "-n", "tailvm"}, "", nil)

	if err := c.PauseVM("testvm"); err != nil {
		t.Fatalf("PauseVM: %v", err)
	}
}

func TestClient_UnpauseVM(t *testing.T) {
	c, r := newFakeClient()
	r.AddResponseKV("/fake/bin/virtctl", []string{"unpause", "vm", "testvm", "-n", "tailvm"}, "", nil)

	if err := c.UnpauseVM("testvm"); err != nil {
		t.Fatalf("UnpauseVM: %v", err)
	}
}

// ── Scale ─────────────────────────────────────────────────────────

func TestClient_Scale_Stopped(t *testing.T) {
	c, r := newFakeClient()
	// VM domain — stopped, no live update needed
	r.AddResponseKV("kubectl", []string{"get", "vm", "testvm", "-n", "tailvm", "-o", "json"}, `{
		"metadata":{"name":"testvm"},
		"spec":{"template":{"spec":{"domain":{"cpu":{"sockets":1,"cores":1,"threads":1},"resources":{"requests":{"memory":"2Gi"}}}}}},
		"status":{"printableStatus":"Stopped"}
	}`, nil)
	r.AddPrefixResponse("kubectl patch vm testvm -n tailvm --type merge -p", "", nil)

	if err := c.Scale("testvm", 4, "8G"); err != nil {
		t.Fatalf("Scale: %v", err)
	}
}

// A small VM has no headroom, so the old maxGuest must go: with it, KubeVirt refuses
// the new size.
func TestClient_Scale_Small(t *testing.T) {
	c, r := newFakeClient()
	r.AddResponseKV("kubectl", []string{"get", "vm", "testvm", "-n", "tailvm", "-o", "json"}, `{
		"metadata":{"name":"testvm"},
		"spec":{"template":{"spec":{"domain":{"memory":{"guest":"2048Mi","maxGuest":"8192Mi"}}}}},
		"status":{"printableStatus":"Stopped"}
	}`, nil)
	r.AddPrefixResponse("kubectl patch vm testvm -n tailvm --type merge -p", "", nil)
	if err := c.Scale("testvm", 0, "512M"); err != nil {
		t.Fatalf("Scale: %v", err)
	}
	calls := r.Calls()
	if last := strings.Join(calls[len(calls)-1].Args, " "); !strings.Contains(last, `"memory":{"guest":"512Mi","maxGuest":null}`) {
		t.Errorf("the patch: %s", last)
	}
}

// ── Volumes ──────────────────────────────────────────────────────

func TestClient_RemoveVolume(t *testing.T) {
	c, r := newFakeClient()
	r.AddResponseKV("/fake/bin/virtctl", []string{"removevolume", "testvm", "--volume-name=disk-2", "-n", "tailvm"}, "", nil)

	if err := c.RemoveVolume("testvm", "disk-2"); err != nil {
		t.Fatalf("RemoveVolume: %v", err)
	}
}

func TestClient_ExpandDisk(t *testing.T) {
	c, r := newFakeClient()
	r.AddResponseKV("kubectl", []string{"patch", "pvc", "testvm-disk", "-n", "tailvm", "--type", "merge", "-p", `{"spec":{"resources":{"requests":{"storage":"40Gi"}}}}`}, "", nil)

	if err := c.ExpandDisk("testvm-disk", "40Gi"); err != nil {
		t.Fatalf("ExpandDisk: %v", err)
	}
}

// ── Snapshots ────────────────────────────────────────────────────

func TestClient_ListSnapshots(t *testing.T) {
	c, r := newFakeClient()
	r.AddResponseKV("kubectl", []string{"get", "vmsnapshot", "-n", "tailvm", "-o", "json"}, `{"items":[]}`, nil)

	snaps, err := c.ListSnapshots("testvm")
	if err != nil {
		t.Fatalf("ListSnapshots: %v", err)
	}
	if snaps == nil {
		t.Error("ListSnapshots returned nil")
	}
}

func TestClient_DeleteSnapshot(t *testing.T) {
	c, r := newFakeClient()
	r.AddResponseKV("kubectl", []string{"delete", "vmsnapshot", "snap1", "-n", "tailvm", "--ignore-not-found"}, "", nil)

	if err := c.DeleteSnapshot("snap1"); err != nil {
		t.Fatalf("DeleteSnapshot: %v", err)
	}
}

// ── Guest info ───────────────────────────────────────────────────

func TestClient_GuestInfo(t *testing.T) {
	c, r := newFakeClient()
	r.AddResponseKV("/fake/bin/virtctl", []string{"guestosinfo", "testvm", "-n", "tailvm"}, `{"name":"fedora","version":"42"}`, nil)
	r.AddResponseKV("/fake/bin/virtctl", []string{"fslist", "testvm", "-n", "tailvm"}, `{"items":[]}`, nil)
	r.AddResponseKV("/fake/bin/virtctl", []string{"userlist", "testvm", "-n", "tailvm"}, `{"items":[]}`, nil)

	info, err := c.GuestInfo("testvm")
	if err != nil {
		t.Fatalf("GuestInfo: %v", err)
	}
	if info["os"] == nil {
		t.Error("missing os field")
	}
}

// ── Events ───────────────────────────────────────────────────────

func TestClient_Events(t *testing.T) {
	c, r := newFakeClient()
	r.AddResponseKV("kubectl", []string{"get", "events", "-n", "tailvm", "-o", "json"}, `{"items":[]}`, nil)

	evs, err := c.Events("testvm")
	if err != nil {
		t.Fatalf("Events: %v", err)
	}
	if evs == nil {
		t.Error("Events returned nil")
	}
}

// ── Template ─────────────────────────────────────────────────────

func TestClient_MarkTemplate(t *testing.T) {
	c, r := newFakeClient()
	r.AddResponseKV("kubectl", []string{"label", "vm", "testvm", "-n", "tailvm", "corral.dev/template=true", "--overwrite"}, "", nil)

	if err := c.MarkTemplate("testvm", true); err != nil {
		t.Fatalf("MarkTemplate(true): %v", err)
	}
}

func TestClient_MarkTemplate_Off(t *testing.T) {
	c, r := newFakeClient()
	r.AddResponseKV("kubectl", []string{"label", "vm", "testvm", "-n", "tailvm", "corral.dev/template-", "--overwrite"}, "", nil)

	if err := c.MarkTemplate("testvm", false); err != nil {
		t.Fatalf("MarkTemplate(false): %v", err)
	}
}

// ── NIC ──────────────────────────────────────────────────────────

func TestClient_AddNIC(t *testing.T) {
	c, r := newFakeClient()
	r.AddPrefixResponse("kubectl patch vm testvm -n tailvm --type json -p", "", nil)

	if err := c.AddNIC("testvm", "default/lan", "eth1"); err != nil {
		t.Fatalf("AddNIC: %v", err)
	}
}

func TestResolveNAD_ExplicitWins(t *testing.T) {
	got, err := ResolveNAD("default/other", []string{"default/lan"})
	if err != nil {
		t.Fatalf("ResolveNAD: %v", err)
	}
	if got != "default/other" {
		t.Errorf("got %q, want the explicit NAD to win", got)
	}
}

func TestResolveNAD_AutoDetectsSingle(t *testing.T) {
	got, err := ResolveNAD("", []string{"default/lan-bridge"})
	if err != nil {
		t.Fatalf("ResolveNAD: %v", err)
	}
	if got != "default/lan-bridge" {
		t.Errorf("got %q, want the cluster's only NAD", got)
	}
}

func TestResolveNAD_ZeroErrors(t *testing.T) {
	if _, err := ResolveNAD("", nil); err == nil {
		t.Error("expected an error when no NAD exists, not a silent no-op")
	}
}

func TestResolveNAD_MultipleErrors(t *testing.T) {
	_, err := ResolveNAD("", []string{"default/lan", "default/other"})
	if err == nil {
		t.Fatal("expected an error when multiple NADs exist and none was specified")
	}
	if !strings.Contains(err.Error(), "default/lan") || !strings.Contains(err.Error(), "default/other") {
		t.Errorf("error should list the ambiguous candidates, got: %v", err)
	}
}

func TestVirtctlSSHArgs_NoForwards(t *testing.T) {
	args := virtctlSSHArgs("tailvm", "root", "", "", 22, nil, "myvm")
	joined := strings.Join(args, " ")
	if strings.Contains(joined, "-L ") {
		t.Errorf("no forwards requested, but found -L in args: %v", args)
	}
	if args[len(args)-1] != "vm/myvm" {
		t.Errorf("expected vm/myvm as the final arg, got %v", args)
	}
}

func TestVirtctlSSHArgs_LocalForwards(t *testing.T) {
	args := virtctlSSHArgs("tailvm", "root", "", "", 22, []string{"8080:localhost:80"}, "myvm")
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "--local-ssh-opts=-L 8080:localhost:80") {
		t.Errorf("expected a --local-ssh-opts=-L forward, got %v", args)
	}
}

func TestVirtctlSSHArgs_IdentityCommandPort(t *testing.T) {
	args := virtctlSSHArgs("tailvm", "root", "/key", "ls /", 2222, nil, "myvm")
	joined := strings.Join(args, " ")
	for _, want := range []string{"--identity-file=/key", "--command=ls /", "--port=2222"} {
		if !strings.Contains(joined, want) {
			t.Errorf("expected %q in args, got %v", want, args)
		}
	}
}

// Exec is virtctl ssh with no terminal: the command, then batch options so a
// missing key fails at once instead of waiting on a prompt, and the target last.
func TestClient_Exec(t *testing.T) {
	c, r := newFakeClient()
	r.AddPrefixResponse("/fake/bin/virtctl ssh", "active\n", nil)
	out, err := c.Exec("myvm", "root", "", "systemctl is-active gdm", 22)
	if err != nil || string(out) != "active\n" {
		t.Fatalf("Exec = %q, %v", out, err)
	}
	args := r.LastCall().Args
	joined := strings.Join(args, " ")
	for _, want := range []string{"--namespace=tailvm", "--username=root", "--command=systemctl is-active gdm",
		"--local-ssh-opts=-o BatchMode=yes", "--local-ssh-opts=-o ServerAliveInterval=5"} {
		if !strings.Contains(joined, want) {
			t.Errorf("Exec args missing %q: %v", want, args)
		}
	}
	if args[len(args)-1] != "vm/myvm" {
		t.Errorf("expected vm/myvm as the final arg, got %v", args)
	}
}

func TestClient_Exec_NonzeroExitIsTheError(t *testing.T) {
	c, r := newFakeClient()
	r.AddPrefixResponse("/fake/bin/virtctl ssh", "inactive\n", errSimulated)
	out, err := c.Exec("myvm", "root", "", "systemctl is-active gdm", 22)
	if err == nil || string(out) != "inactive\n" {
		t.Fatalf("Exec = %q, %v; want the output and the error", out, err)
	}
}

var errSimulated = errTestSentinel

var errTestSentinel = &testError{"simulated"}

type testError struct{ msg string }

func (e *testError) Error() string { return e.msg }

// ── EnsureVMAbsent ────────────────────────────────────────────────

func ensureAbsentArgs(name string) []string {
	return []string{"get", "vm", "--ignore-not-found", "-o", "name", "-n", "tailvm", name}
}

func TestClient_EnsureVMAbsent(t *testing.T) {
	for _, tt := range []struct {
		name    string
		out     string
		err     error
		wantErr string
	}{
		{name: "absent", out: ""},
		{name: "other VM with a longer name", out: "virtualmachine.kubevirt.io/testvm-2"},
		{name: "exists", out: "virtualmachine.kubevirt.io/testvm", wantErr: "already exists"},
		{name: "exists after a warning", out: "Warning: something\nvirtualmachine.kubevirt.io/testvm\n", wantErr: "already exists"},
		{name: "kubectl fails", out: "forbidden", err: errSimulated, wantErr: "cannot tell whether VM"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c, r := newFakeClient()
			r.AddResponseKV("kubectl", ensureAbsentArgs("testvm"), tt.out, tt.err)
			err := c.EnsureVMAbsent("testvm")
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("EnsureVMAbsent: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("EnsureVMAbsent err = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

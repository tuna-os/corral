package web

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tuna-os/corral/pkg/config"
	"github.com/tuna-os/corral/pkg/kubevirt"
)

func TestHandleCreateVM_Windows(t *testing.T) {
	fx := NewTestFixture()
	defer fx.Close()

	// EnsureNamespace + PreferredStorageClass + 3 applies (ISO DV, disk PVC, VM).
	fx.Runner.AddResponseKV("kubectl", []string{"apply", "-f", "-"}, "applied", nil)
	fx.Runner.AddResponseKV("kubectl", []string{"get", "sc", "-o", "json"}, `{"items":[]}`, nil)

	resp := mustPost(t, fx.Server.URL+"/api/vms",
		`{"name":"winvm","windows":true,"iso":"https://example.com/Win11.iso","cpu":4,"mem":"8Gi","disk":"64Gi"}`)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("got %d, want 201 — %s", resp.StatusCode, b)
	}

	// The applied VM manifest must carry the Windows tuning + virtio drivers.
	var sawWindowsVM, sawISODV bool
	for _, c := range fx.Runner.Calls() {
		if len(c.Args) > 0 && c.Args[0] == "apply" {
			if strings.Contains(c.Stdin, `"tpm"`) && strings.Contains(c.Stdin, "virtio-container-disk") {
				sawWindowsVM = true
			}
			if strings.Contains(c.Stdin, "winvm-iso") && strings.Contains(c.Stdin, "Win11.iso") {
				sawISODV = true
			}
		}
	}
	if !sawWindowsVM {
		t.Error("no applied manifest had the Windows-tuned VM (tpm + virtio-win)")
	}
	if !sawISODV {
		t.Error("no applied manifest imported the installer ISO")
	}
}

func TestHandleCreateVM_WindowsRequiresISO(t *testing.T) {
	fx := NewTestFixture()
	defer fx.Close()
	resp := mustPost(t, fx.Server.URL+"/api/vms", `{"name":"winvm","windows":true}`)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("got %d, want 400 (missing ISO)", resp.StatusCode)
	}
}

func TestSnapSchedule_SetAndGet(t *testing.T) {
	fx := NewTestFixture()
	defer fx.Close()

	fx.Runner.AddResponseKV("kubectl", []string{"apply", "-f", "-"}, "applied", nil)

	resp := mustPost(t, fx.Server.URL+"/api/vms/tailvm/myvm/snapschedule",
		`{"every":"6h","keep":10}`)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("got %d, want 200 — %s", resp.StatusCode, b)
	}
	var body map[string]string
	json.NewDecoder(resp.Body).Decode(&body)
	if body["schedule"] != "0 */6 * * *" {
		t.Errorf("schedule = %q, want 0 */6 * * *", body["schedule"])
	}

	// A CronJob with the snapsched label must have been applied.
	var sawCron bool
	for _, c := range fx.Runner.Calls() {
		if len(c.Args) > 0 && c.Args[0] == "apply" &&
			strings.Contains(c.Stdin, "CronJob") && strings.Contains(c.Stdin, snapschedLabel) {
			sawCron = true
		}
	}
	if !sawCron {
		t.Error("no CronJob manifest with the snapsched label was applied")
	}
}

func TestSnapSchedule_BadEvery(t *testing.T) {
	fx := NewTestFixture()
	defer fx.Close()
	resp := mustPost(t, fx.Server.URL+"/api/vms/tailvm/myvm/snapschedule", `{"every":"banana"}`)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("got %d, want 400 for bad 'every'", resp.StatusCode)
	}
}

func TestPowerSchedule_SetGetClear(t *testing.T) {
	fx := NewTestFixture()
	defer fx.Close()
	fx.Runner.AddResponseKV("kubectl", []string{"apply", "-f", "-"}, "applied", nil)

	resp := mustPost(t, fx.Server.URL+"/api/vms/tailvm/devbox/powerschedule",
		`{"start":"0 9 * * 1-5","stop":"0 18 * * 1-5"}`)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("got %d, want 200 — %s", resp.StatusCode, b)
	}
	// Both start and stop CronJobs applied with the schedule label.
	var start, stop bool
	for _, c := range fx.Runner.Calls() {
		if len(c.Args) > 0 && c.Args[0] == "apply" && strings.Contains(c.Stdin, powerLabel) {
			if strings.Contains(c.Stdin, "corral-start-devbox") {
				start = true
			}
			if strings.Contains(c.Stdin, "corral-stop-devbox") {
				stop = true
			}
		}
	}
	if !start || !stop {
		t.Errorf("expected start(%v) and stop(%v) CronJobs applied", start, stop)
	}
}

func TestPowerSchedule_BadCron(t *testing.T) {
	fx := NewTestFixture()
	defer fx.Close()
	resp := mustPost(t, fx.Server.URL+"/api/vms/tailvm/devbox/powerschedule", `{"start":"9am"}`)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("got %d, want 400 for non-cron start", resp.StatusCode)
	}
}

func TestBootcRebuild_UnavailableOrNoImage(t *testing.T) {
	fx := NewTestFixture()
	defer fx.Close()
	resp := mustPost(t, fx.Server.URL+"/api/vms/tailvm/novm/bootc/rebuild", `{}`)
	defer resp.Body.Close()
	// Without the bootc tag → 400 (unavailable). With it → 400 (no recorded
	// image for an unknown VM). Either way a 400 with a helpful message.
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("got %d, want 400", resp.StatusCode)
	}
	b, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(b), "error") {
		t.Errorf("expected an error message, got %s", b)
	}
}

// appliedStdin returns the manifests the fixture's runner was asked to apply.
// applyArgs drops the leading --context=<name> that a context-bound runner
// adds, so a call is compared by what kubectl is asked to do.
func applyArgs(args []string) []string {
	if len(args) > 0 && strings.HasPrefix(args[0], "--context=") {
		return args[1:]
	}
	return args
}

func appliedStdin(fx *TestFixture) []string {
	var out []string
	for _, c := range fx.Runner.Calls() {
		// A request bound to a context puts --context=<name> in front.
		if slices.Equal(applyArgs(c.Args), []string{"apply", "-f", "-"}) {
			out = append(out, c.Stdin)
		}
	}
	return out
}

func TestHandleCreateVM_WindowsExistingISOPVC(t *testing.T) {
	fx := NewTestFixture()
	defer fx.Close()
	fx.Runner.AddResponseKV("kubectl", []string{"apply", "-f", "-"}, "applied", nil)
	fx.Runner.AddResponseKV("kubectl", []string{"get", "sc", "-o", "json"}, `{"items":[]}`, nil)

	resp := mustPost(t, fx.Server.URL+"/api/vms",
		`{"name":"winvm","windows":true,"isoPvc":"uploaded-win11","cpu":4,"mem":"8Gi","disk":"64Gi"}`)
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusCreated {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("got %d, want 201 — %s", resp.StatusCode, b)
	}
	sawVM := false
	for _, in := range appliedStdin(fx) {
		if strings.Contains(in, `"kind":"DataVolume"`) {
			t.Errorf("an ISO DataVolume was applied: %s", in)
		}
		if strings.Contains(in, `"kind":"VirtualMachine"`) {
			sawVM = true
			if !strings.Contains(in, `"claimName":"uploaded-win11"`) || strings.Contains(in, "winvm-iso") {
				t.Errorf("VM does not use the existing ISO PVC: %s", in)
			}
		}
	}
	if !sawVM {
		t.Error("no VM applied")
	}
}

func TestHandleCreateVM_WindowsUnattended(t *testing.T) {
	for _, tc := range []struct {
		body       string
		wantSecret bool
	}{
		{`{"name":"winvm","windows":true,"iso":"https://example.com/Win11.iso"}`, true},
		{`{"name":"winvm","windows":true,"iso":"https://example.com/Win11.iso","unattended":true}`, true},
		{`{"name":"winvm","windows":true,"iso":"https://example.com/Win11.iso","unattended":false}`, false},
	} {
		fx := NewTestFixture()
		fx.Runner.AddResponseKV("kubectl", []string{"apply", "-f", "-"}, "applied", nil)
		fx.Runner.AddResponseKV("kubectl", []string{"get", "sc", "-o", "json"}, `{"items":[]}`, nil)
		resp := mustPost(t, fx.Server.URL+"/api/vms", tc.body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("%s: got %d, want 201", tc.body, resp.StatusCode)
		}
		saw := false
		for _, in := range appliedStdin(fx) {
			if strings.Contains(in, "autounattend.xml") {
				saw = true
			}
		}
		if saw != tc.wantSecret {
			t.Errorf("%s: autounattend Secret applied = %v, want %v", tc.body, saw, tc.wantSecret)
		}
		fx.Close()
	}
}

func TestHandleCreateVM_WindowsISOAndISOPVCExclusive(t *testing.T) {
	fx := NewTestFixture()
	defer fx.Close()
	resp := mustPost(t, fx.Server.URL+"/api/vms",
		`{"name":"winvm","windows":true,"iso":"https://example.com/Win11.iso","isoPvc":"x"}`)
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("got %d, want 400", resp.StatusCode)
	}
}

func TestHandleCreateVM_WindowsCustomVirtioImage(t *testing.T) {
	custom := "quay.io/kubevirt/virtio-container-disk:v1.10.0"
	for _, tc := range []struct {
		name string
		body string
		want string
	}{
		{
			name: "custom",
			body: `{"name":"winvm","windows":true,"iso":"https://example.com/Win11.iso","virtioImage":"` + custom + `"}`,
			want: custom,
		},
		{
			name: "empty uses default pinned image",
			body: `{"name":"winvm","windows":true,"iso":"https://example.com/Win11.iso","virtioImage":""}`,
			want: kubevirt.VirtioWinImage,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := NewTestFixture()
			defer fx.Close()
			fx.Runner.AddResponseKV("kubectl", []string{"apply", "-f", "-"}, "applied", nil)
			fx.Runner.AddResponseKV("kubectl", []string{"get", "sc", "-o", "json"}, `{"items":[]}`, nil)

			resp := mustPost(t, fx.Server.URL+"/api/vms", tc.body)
			defer func() { _ = resp.Body.Close() }()
			if resp.StatusCode != http.StatusCreated {
				b, _ := io.ReadAll(resp.Body)
				t.Fatalf("got %d, want 201 — %s", resp.StatusCode, b)
			}
			sawVM := false
			for _, in := range appliedStdin(fx) {
				if strings.Contains(in, `"kind":"VirtualMachine"`) {
					sawVM = true
					if !strings.Contains(in, `"image":"`+tc.want+`"`) {
						t.Errorf("VM manifest missing virtio image %q: %s", tc.want, in)
					}
				}
			}
			if !sawVM {
				t.Fatal("no VirtualMachine applied")
			}
		})
	}
}

func TestHandleCreateVM_Template(t *testing.T) {
	t.Run("clones template and saves registry entry", func(t *testing.T) {
		withContexts(t, config.ContextConfig{Name: "prod", Backend: "kubevirt", Context: "prod"})
		fx := NewTestFixture()
		defer fx.Close()
		fx.Runner.AddResponse("kubectl --context=prod apply -f -", "applied", nil)

		resp := mustPost(t, fx.Server.URL+"/api/vms",
			`{"name":"winclone","target":"prod","namespace":"isos","template":"win11-golden"}`)
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusCreated {
			b, _ := io.ReadAll(resp.Body)
			t.Fatalf("got %d, want 201 — %s", resp.StatusCode, b)
		}
		sawClone := false
		for _, in := range appliedStdin(fx) {
			if strings.Contains(in, `"kind":"VirtualMachineClone"`) &&
				strings.Contains(in, `"name":"win11-golden"`) &&
				strings.Contains(in, `"name":"winclone"`) &&
				strings.Contains(in, `"namespace":"isos"`) {
				sawClone = true
			}
		}
		if !sawClone {
			t.Fatalf("no VirtualMachineClone applied for template: %v", appliedStdin(fx))
		}
		if _, ok := store.Get("kubevirt/prod/isos/winclone"); !ok {
			t.Error("cloned VM was not saved in the registry")
		}
	})

	t.Run("exposes the clone on the tailnet", func(t *testing.T) {
		withContexts(t, config.ContextConfig{Name: "prod", Backend: "kubevirt", Context: "prod"})
		fx := NewTestFixture()
		defer fx.Close()
		fx.Runner.AddResponse("kubectl --context=prod apply -f -", "applied", nil)
		fx.Runner.AddResponse("kubectl --context=prod get ingressclass tailscale", "tailscale", nil)

		resp := mustPost(t, fx.Server.URL+"/api/vms",
			`{"name":"winclone","target":"prod","namespace":"isos","template":"win11-golden"}`)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("got %d, want 201", resp.StatusCode)
		}
		// ApplyProxy runs after the response, so wait for it.
		deadline := time.Now().Add(5 * time.Second)
		for {
			for _, in := range appliedStdin(fx) {
				if strings.Contains(in, "winclone-proxy") {
					return
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("no tailnet proxy applied for the clone: %v", appliedStdin(fx))
			}
			time.Sleep(10 * time.Millisecond)
		}
	})

	t.Run("does not expose a clone that failed", func(t *testing.T) {
		withContexts(t, config.ContextConfig{Name: "prod", Backend: "kubevirt", Context: "prod"})
		fx := NewTestFixture()
		defer fx.Close()
		fx.Runner.AddResponse("kubectl --context=prod apply -f -", "", errors.New("clone refused"))
		fx.Runner.AddResponse("kubectl --context=prod get ingressclass tailscale", "tailscale", nil)

		resp := mustPost(t, fx.Server.URL+"/api/vms",
			`{"name":"winclone","target":"prod","namespace":"isos","template":"win11-golden"}`)
		_ = resp.Body.Close()
		if resp.StatusCode < 400 {
			t.Fatalf("got %d, want an error status", resp.StatusCode)
		}
		time.Sleep(100 * time.Millisecond)
		for _, in := range appliedStdin(fx) {
			if strings.Contains(in, "-proxy") {
				t.Errorf("proxy applied for a failed clone: %s", in)
			}
		}
	})

	t.Run("rejects conflicting source fields", func(t *testing.T) {
		for _, body := range []string{
			`{"name":"c","template":"golden","iso":"https://example.com/a.iso"}`,
			`{"name":"c","template":"golden","image":"fedora"}`,
			`{"name":"c","template":"golden","containerDisk":"quay.io/a:b"}`,
			`{"name":"c","template":"golden","import":"https://example.com/a.qcow2"}`,
			`{"name":"c","template":"golden","pvc":"disk-1"}`,
			`{"name":"c","template":"golden","bootc":"ghcr.io/a/b:1"}`,
			`{"name":"c","template":"golden","windows":true}`,
			`{"name":"c","template":"golden","isoPvc":"win-iso"}`,
		} {
			fx := NewTestFixture()
			resp := mustPost(t, fx.Server.URL+"/api/vms", body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusBadRequest {
				t.Errorf("%s: got %d, want 400", body, resp.StatusCode)
			}
			if len(appliedStdin(fx)) != 0 {
				t.Errorf("%s: applied manifests despite conflict", body)
			}
			fx.Close()
		}
	})

	t.Run("rejects options a clone cannot honour", func(t *testing.T) {
		withContexts(t, config.ContextConfig{Name: "prod", Backend: "kubevirt", Context: "prod"})
		for _, extra := range []string{
			`"storageClass":"fast"`, `"mem":"8Gi"`, `"cpu":4`, `"disk":"40Gi"`, `"node":"n1"`,
			`"cloudInit":"#cloud-config"`, `"sshKey":"ssh-ed25519 AAAA"`, `"instancetype":"u1.small"`,
			`"preference":"fedora"`, `"firmware":"uefi"`, `"unattended":false`, `"virtioImage":"quay.io/a:b"`,
		} {
			fx := NewTestFixture()
			resp := mustPost(t, fx.Server.URL+"/api/vms", `{"name":"c","target":"prod","template":"golden",`+extra+`}`)
			b, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusBadRequest {
				t.Errorf("%s: got %d, want 400 — %s", extra, resp.StatusCode, b)
			}
			if len(appliedStdin(fx)) != 0 {
				t.Errorf("%s: applied manifests despite the refusal", extra)
			}
			fx.Close()
		}
	})

	t.Run("refuses existing VM", func(t *testing.T) {
		withContexts(t, config.ContextConfig{Name: "prod", Backend: "kubevirt", Context: "prod"})
		fx := NewTestFixture()
		defer fx.Close()
		fx.Runner.AddResponse("kubectl --context=prod get vm --ignore-not-found -o name -n corral-vms web",
			"virtualmachine.kubevirt.io/web\n", nil)

		resp := mustPost(t, fx.Server.URL+"/api/vms", `{"name":"web","target":"prod","template":"golden"}`)
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusConflict {
			t.Fatalf("got %d, want 409", resp.StatusCode)
		}
	})

	t.Run("rejects non-kubevirt backend", func(t *testing.T) {
		withContexts(t, config.ContextConfig{Name: "box", Backend: "incus", Context: "box"})
		fx := NewTestFixture()
		defer fx.Close()

		resp := mustPost(t, fx.Server.URL+"/api/vms", `{"name":"web","target":"box","template":"golden"}`)
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("got %d, want 400", resp.StatusCode)
		}
	})
}

func TestHandleCreateVM_VirtioImageNeedsWindowsOnKubeVirt(t *testing.T) {
	withContexts(t,
		config.ContextConfig{Name: "prod", Backend: "kubevirt", Context: "prod"},
		config.ContextConfig{Name: "box", Backend: "incus", Context: "box"})
	for name, body := range map[string]string{
		"without windows":          `{"name":"v","target":"prod","image":"fedora","virtioImage":"quay.io/a:b"}`,
		"windows off kubevirt":     `{"name":"v","target":"box","windows":true,"iso":"https://example.com/a.iso","virtioImage":"quay.io/a:b"}`,
		"non-windows off kubevirt": `{"name":"v","target":"box","image":"debian","virtioImage":"quay.io/a:b"}`,
		"an option-like value":     `{"name":"v","target":"prod","windows":true,"iso":"https://example.com/a.iso","virtioImage":"--evil"}`,
	} {
		t.Run(name, func(t *testing.T) {
			fx := NewTestFixture()
			defer fx.Close()
			resp := mustPost(t, fx.Server.URL+"/api/vms", body)
			defer func() { _ = resp.Body.Close() }()
			if resp.StatusCode != http.StatusBadRequest {
				t.Fatalf("got %d, want 400", resp.StatusCode)
			}
			if len(appliedStdin(fx)) != 0 {
				t.Error("applied manifests despite the refusal")
			}
		})
	}
}

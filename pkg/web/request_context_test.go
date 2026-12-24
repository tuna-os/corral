package web

import (
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/kubevirt"
	"github.com/tuna-os/corral/pkg/shell"
)

func do(t *testing.T, method, url, body string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

// A request that names a cluster must not read or change another one.
func TestRequestContext_ReachesEveryKubectlCall(t *testing.T) {
	const vm = "/api/vms/team/web"
	for _, tc := range []struct{ method, path, body string }{
		{"GET", vm + "/powerschedule", ""},
		{"POST", vm + "/powerschedule", `{"stop":"0 18 * * *"}`},
		{"POST", vm + "/powerschedule", `{"start":"0 9 * * *"}`},
		{"DELETE", vm + "/powerschedule", ""},
		{"GET", vm + "/snapschedule", ""},
		{"DELETE", vm + "/snapschedule", ""},
		{"GET", "/api/gpus", ""},
		{"GET", vm + "/gpus", ""},
		{"POST", vm + "/gpus", `{"device":"nvidia.com/GP104"}`},
		{"DELETE", vm + "/gpus/gpu1", ""},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			fx := NewTestFixture()
			defer fx.Close()
			fx.Runner.AddPrefixResponse("kubectl", "", nil)
			fx.Runner.AddPrefixResponse("kubectl --context=prod get vm web", `[{"name":"gpu1","deviceName":"d"}]`, nil)
			resp := do(t, tc.method, fx.Server.URL+tc.path+"?context=prod", tc.body)
			if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusConflict {
				t.Errorf("status %d", resp.StatusCode)
			}
			calls := fx.Runner.Calls()
			if len(calls) == 0 {
				t.Fatal("no command ran")
			}
			for _, c := range calls {
				if len(c.Args) == 0 || c.Args[0] != "--context=prod" {
					t.Errorf("ran outside the requested cluster: %s %v", c.Name, c.Args)
				}
			}
		})
	}
}

func TestExport_AsksTheRequestedClusterWhetherTheVMRuns(t *testing.T) {
	fx := NewTestFixture()
	defer fx.Close()
	fx.Runner.AddResponse("kubectl --context=prod get vmi web -n team", "web Running", nil)
	resp := do(t, "GET", fx.Server.URL+"/api/vms/team/web/export?context=prod", "")
	if resp.StatusCode != http.StatusConflict {
		t.Errorf("status %d, want 409: the VM runs in the requested cluster", resp.StatusCode)
	}
}

// A boundary that could not be cleared still fires, so it is not cleared.
func TestPowerSchedule_ReportsAFailedClear(t *testing.T) {
	for _, tc := range []struct{ name, method, body, failing string }{
		{"blank start", "POST", `{"stop":"0 18 * * *"}`, startJobName("web")},
		{"blank stop", "POST", `{"start":"0 9 * * *"}`, stopJobName("web")},
		{"delete, start fails", "DELETE", "", startJobName("web")},
		{"delete, stop fails", "DELETE", "", stopJobName("web")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := NewTestFixture()
			defer fx.Close()
			fx.Runner.AddPrefixResponse("kubectl", "", nil)
			fx.Runner.AddPrefixResponse("kubectl delete cronjob "+tc.failing, "forbidden", errors.New("exit status 1"))
			resp := do(t, tc.method, fx.Server.URL+"/api/vms/team/web/powerschedule", tc.body)
			if resp.StatusCode != http.StatusInternalServerError {
				t.Errorf("status %d, want 500", resp.StatusCode)
			}
		})
	}
}

// virtctlAt is a runner that finds virtctl at path. The upload runs virtctl
// itself, to stream its progress, so the fake runner never sees the call.
type virtctlAt struct {
	shell.Runner
	path string
}

func (v virtctlAt) LookPath(string) (string, error) { return v.path, nil }

func TestUploadDataVolume_GoesToTheRequestedCluster(t *testing.T) {
	fx := NewTestFixture()
	defer fx.Close()
	log := stubConsole(t, "virtctl")
	kubevirt.SetDefaultRunner(virtctlAt{fx.Runner, filepath.Join(filepath.Dir(log), "virtctl")})
	resp := do(t, "POST", fx.Server.URL+"/api/datavolumes/upload?name=iso1&size=1Gi&context=prod", "image")
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("status %d, want 202", resp.StatusCode)
	}
	var body map[string]string
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	task, ok := tasks.get(body["task"])
	if !ok {
		t.Fatalf("no task in %v", body)
	}
	task.wait()
	if argv := readArgv(t, log); !strings.HasPrefix(argv, "--context=prod image-upload dv iso1 ") {
		t.Errorf("virtctl %s, want it bound to the prod context", argv)
	}
}

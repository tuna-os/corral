package main

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/vdi"
)

const deskSettings = `{"metadata":{"name":"corral-vdi-pool-desk","namespace":"ns1","resourceVersion":"5","labels":{"corral.dev/vdi-pool":"desk"}},"data":{"spec":%q}}`

func TestPoolSetAndShow(t *testing.T) {
	fake, _ := vdiFake(t)
	fake.AddPrefixResponse("kubectl get vm -n ns1 -o json -l", fmt.Sprintf(poolVM, `,"corral.dev/vdi-mode":"ephemeral"`), nil)
	fake.AddPrefixResponse("kubectl get lease -n ns1 -l corral.dev/vdi-pool=desk", `{"items":[]}`, nil)
	fake.AddPrefixResponse("kubectl get lease -n ns1 -l corral.dev/vdi-reserved", "", nil)
	fake.AddPrefixResponse("kubectl patch configmap corral-vdi-pool-desk", "", nil)
	noPoolSettings(fake)

	out, err := runVDI("", "pool", "show", "desk")
	if err != nil || !strings.Contains(out, "older Corral") || !strings.Contains(out, "desk-golden") || !strings.Contains(out, "20Gi") || !strings.Contains(out, "1: 0 in use, 1 free") {
		t.Fatalf("show of an old pool = %v\n%s", err, out)
	}
	if _, err := runVDI("", "pool", "set", "desk"); err == nil {
		t.Error("pool set without a setting is accepted")
	}
	if _, err := runVDI("", "pool", "set", "desk", "--max", "5"); err == nil {
		t.Error("pool set accepts a limit that nothing keeps")
	}

	spec := `{"version":1,"description":"Design","source":{"from":"desk-golden","mode":"ephemeral"}}`
	fake.AddPrefixResponse("kubectl get configmap corral-vdi-pool-desk", fmt.Sprintf(deskSettings, spec), nil)
	if out, err = runVDI("", "pool", "show", "desk"); err != nil || !strings.Contains(out, "Design") || strings.Contains(out, "older Corral") {
		t.Fatalf("show = %v\n%s", err, out)
	}
	if out, err = runVDI("", "pool", "show", "desk", "--json"); err != nil || !strings.Contains(out, `"description": "Design"`) {
		t.Fatalf("show --json = %v\n%s", err, out)
	}
	if _, err := runVDI("", "pool", "set", "desk", "--description", ""); err != nil {
		t.Fatal(err)
	}
	if last := strings.Join(fake.LastCall().Args, " "); !strings.HasPrefix(last, "patch configmap") || strings.Contains(last, "Design") || !strings.Contains(last, `"resourceVersion":"5"`) {
		t.Errorf("last command = %s", last)
	}

	if _, err := runVDI("", "pool", "set", "desk", "--idle", "30m"); err != nil || !strings.Contains(strings.Join(fake.LastCall().Args, " "), `\"idle\":\"30m\"`) {
		t.Errorf("--idle 30m = %v, %v", err, fake.LastCall().Args)
	}
	if _, err := runVDI("", "pool", "set", "desk", "--idle", "30"); err == nil || !strings.Contains(err.Error(), "--idle") {
		t.Errorf("--idle 30 = %v", err)
	}

	fake.AddPrefixResponse("kubectl get configmap corral-vdi-pool-desk", fmt.Sprintf(deskSettings, `{"version":9}`), nil)
	for _, args := range [][]string{{"show", "desk"}, {"set", "desk", "--description", "x"}} {
		if _, err := runVDI("", append([]string{"pool"}, args...)...); !errors.Is(err, vdi.ErrPoolSettings) || !strings.Contains(err.Error(), `"desk"`) {
			t.Errorf("%v with the settings of a newer Corral = %v", args, err)
		}
	}
}

func TestPoolList_HasPoolsWithoutMembers(t *testing.T) {
	fake, _ := vdiFake(t)
	spec := `{"version":1,"source":{"mode":"ephemeral"}}`
	fake.AddPrefixResponse("kubectl get configmap -A -l", `{"items":[`+fmt.Sprintf(deskSettings, spec)+`,`+strings.ReplaceAll(fmt.Sprintf(deskSettings, "{}"), "desk", "lab")+`]}`, nil)
	pools, err := withEmptyPools([]vdi.Pool{{Name: "desk", Namespace: "other"}})
	if len(pools) != 2 || pools[1].Name != "desk" || pools[1].Namespace != "ns1" {
		t.Errorf("pools = %+v", pools)
	}
	if err == nil || !strings.Contains(err.Error(), `"lab"`) {
		t.Errorf("the pool with broken settings is not named: %v", err)
	}
}

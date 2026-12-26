package main

import (
	"fmt"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/config"
	"github.com/tuna-os/corral/pkg/registry"
	"github.com/tuna-os/corral/pkg/types"
	"github.com/tuna-os/corral/pkg/vdi"
)

func TestPoolScale_SaysHowToDeleteUsedDesktops(t *testing.T) {
	fake, _ := vdiFake(t)
	noPoolSettings(fake)
	fake.AddPrefixResponse("kubectl get lease -n ns1 -l corral.dev/vdi-pool=desk", `{"items":[]}`, nil)
	fake.AddPrefixResponse("kubectl get vm -n ns1 -o json -l", `{"items":[
		{"metadata":{"name":"desk-1","labels":{"corral.dev/vdi-pool":"desk"}}},
		{"metadata":{"name":"desk-2","labels":{"corral.dev/vdi-pool":"desk"}}}]}`, nil)
	_, err := runVDI("", "pool", "scale", "desk", "--size", "1")
	if err == nil || !strings.Contains(err.Error(), "--delete-used") || !strings.Contains(err.Error(), "desk-2, desk-1") {
		t.Fatalf("scale = %v", err)
	}
	if called(fake, "kubectl delete") || called(fake, "kubectl create") {
		t.Error("the refused scale changed something")
	}
	if out, err := runVDI("", "pool", "scale", "desk", "--size", "2"); err != nil || !strings.Contains(out, "has 2 desktops") {
		t.Errorf("scale to the size that it has = %q, %v", out, err)
	}
	for _, args := range [][]string{{}, {"--size", "0"}} {
		if _, err := runVDI("", append([]string{"pool", "scale", "desk"}, args...)...); err == nil {
			t.Errorf("scale %v is accepted", args)
		}
	}
	// A pool that does not know its template.
	if _, err := runVDI("", "pool", "scale", "desk", "--size", "3"); err == nil || !strings.Contains(err.Error(), "--from") {
		t.Errorf("growing without a template = %v", err)
	}
}

func TestRegisterMembers(t *testing.T) {
	vdiFake(t)
	for _, step := range []struct {
		done vdi.PoolScale
		want string
	}{
		{vdi.PoolScale{Added: []string{"desk-2", "desk-3"}}, "true true"},
		{vdi.PoolScale{Deleted: []string{"desk-3"}}, "true false"},
	} {
		if err := registerMembers("ns1", step.done); err != nil {
			t.Fatal(err)
		}
		store, err := registry.NewStore()
		if err != nil {
			t.Fatal(err)
		}
		has := func(name string) bool {
			_, ok := store.GetRef(types.InstanceRef{Backend: "kubevirt", Context: config.KubeContext(), Namespace: "ns1", Name: name})
			return ok
		}
		if got := fmt.Sprint(has("desk-2"), " ", has("desk-3")); got != step.want {
			t.Errorf("after %+v the registry has desk-2, desk-3: %s, want %s", step.done, got, step.want)
		}
	}
}

func TestPoolScale_ByItself(t *testing.T) {
	fake, _ := vdiFake(t)
	scaling := `{"metadata":{"name":"corral-vdi-pool-desk","resourceVersion":"7","labels":{"corral.dev/vdi-pool":"desk"}},"data":{"spec":"{\"version\":1,\"source\":{\"mode\":\"persistent\",\"from\":\"golden\"},\"scale\":{\"min\":2,\"max\":9,\"ready\":1}}"}}`
	fake.AddPrefixResponse("kubectl get configmap corral-vdi-pool-desk", scaling, nil)
	fake.AddPrefixResponse("kubectl get lease -n ns1", `{"items":[]}`, nil)
	fake.AddPrefixResponse("kubectl get vm -n ns1 -o json -l", `{"items":[{"metadata":{"name":"desk-1","labels":{"corral.dev/vdi-pool":"desk"}}}]}`, nil)
	fake.AddPrefixResponse("kubectl patch configmap", "", nil)
	fake.AddPrefixResponse("kubectl annotate vm desk-1", "", nil)
	for _, c := range []struct{ args, want string }{
		{"--size 3", "--fixed --size 3"},
		{"--max 5 --size 3", "do not go with"},
		{"--max 5 --fixed", "do not go with"},
		{"--max 1", "min"},
		{"--ready -1", "ready"},
	} {
		_, err := runVDI("", append([]string{"pool", "scale", "desk"}, strings.Fields(c.args)...)...)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("scale %s = %v, want %q", c.args, err, c.want)
		}
	}
	for _, args := range [][]string{{"--busy", "mon-fri 07:00-10:00 UTC"}, {"--busy", "mornings", "--busy-min", "5"}, {"--busy", "none", "--size", "3"}} {
		if _, err := runVDI("", append([]string{"pool", "scale", "desk"}, args...)...); err == nil {
			t.Errorf("scale %q is accepted", args)
		}
	}
	if called(fake, "kubectl patch") || called(fake, "kubectl delete") {
		t.Fatal("a refused scale changed something")
	}
	out, err := runVDI("", "pool", "scale", "desk", "--busy", "mon-fri 07:00-10:00 UTC", "--busy-min", "5")
	if err != nil || !strings.Contains(out, "at least 5 mon-fri 07:00-10:00 UTC") {
		t.Errorf("busy hours = %q, %v", out, err)
	}
	for _, c := range []struct{ args, out, spec string }{
		{"--max 40 --ready 3", "changes its size by itself", `"scale":{"min":2,"max":40,"ready":3}`},
		{"--fixed", "keeps the desktops", ""},
	} {
		out, err := runVDI("", append([]string{"pool", "scale", "desk"}, strings.Fields(c.args)...)...)
		if err != nil || !strings.Contains(out, c.out) {
			t.Errorf("scale %s = %q, %v", c.args, out, err)
		}
		wrote := ""
		for _, call := range fake.Calls() {
			if call.Name == "kubectl" && call.Args[0] == "patch" {
				wrote = strings.ReplaceAll(strings.Join(call.Args, " "), `\"`, `"`)
			}
		}
		if !strings.Contains(wrote, `"spec"`) || !strings.Contains(wrote, c.spec) || c.spec == "" && strings.Contains(wrote, "scale") {
			t.Errorf("scale %s wrote %s", c.args, wrote)
		}
	}
}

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

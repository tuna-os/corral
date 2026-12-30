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
	fake.AddResponse("kubectl annotate vm desk-1 -n ns1 corral.dev/vdi-settings=true --overwrite", "", nil)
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

	for _, value := range []string{"4h", ""} {
		_, err := runVDI("", "pool", "set", "desk", "--grace", value)
		if wrote := strings.Contains(strings.Join(fake.LastCall().Args, " "), `\"disconnectGrace\":\"4h\"`); err != nil || value != "" && !wrote {
			t.Errorf("--grace %q = %v, %v", value, err, fake.LastCall().Args)
		}
	}
	if _, err := runVDI("", "pool", "set", "desk", "--grace", "soon"); err == nil || !strings.Contains(err.Error(), "--grace") {
		t.Errorf("--grace soon = %v", err)
	}
	fake.AddPrefixResponse("kubectl get configmap corral-vdi-pool-desk", fmt.Sprintf(deskSettings, `{"version":1,"disconnectGrace":"4h","source":{"mode":"persistent"}}`), nil)
	if out, err := runVDI("", "pool", "show", "desk"); err != nil || !strings.Contains(out, "grace          4h") {
		t.Errorf("show = %q, %v", out, err)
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

func TestPoolSet_Rules(t *testing.T) {
	fake, _ := vdiFake(t)
	fake.AddPrefixResponse("kubectl get vm -n ns1 -o json -l", fmt.Sprintf(poolVM, ""), nil)
	fake.AddPrefixResponse("kubectl get lease -n ns1", `{"items":[]}`, nil)
	fake.AddPrefixResponse("kubectl get lease -n ns1 -l corral.dev/vdi-reserved", "", nil)
	fake.AddPrefixResponse("kubectl patch configmap corral-vdi-pool-desk", "", nil)
	fake.AddPrefixResponse("kubectl annotate vm", "", nil)
	spec := `{"version":1,"rules":{"files":"off","usb":"off"},"source":{"from":"desk-golden","mode":"ephemeral"}}`
	fake.AddPrefixResponse("kubectl get configmap corral-vdi-pool-desk", fmt.Sprintf(deskSettings, spec), nil)

	if out, err := runVDI("", "pool", "show", "desk"); err != nil || !strings.Contains(out, "files=off, usb=off") {
		t.Errorf("show = %v\n%s", err, out)
	}
	for flags, want := range map[string]string{
		"--rule clipboard=off --rule usb=on": `"rules\":{\"clipboard\":\"off\",\"files\":\"off\"}`,
		"--rule printers=off,folders=off":    `"rules\":{\"files\":\"off\",\"folders\":\"off\",\"printers\":\"off\",\"usb\":\"off\"}`,
		"--rule=":                            `"spec":"{\"version\":1,\"source\"`,
	} {
		if out, err := runVDI("", append([]string{"pool", "set", "desk"}, strings.Fields(flags)...)...); err != nil {
			t.Fatalf("%s: %v\n%s", flags, err, out)
		}
		got, marked := "", false
		for _, c := range fake.Calls() {
			switch line := strings.Join(c.Args, " "); {
			case strings.HasPrefix(line, "patch configmap"):
				got = line
			case strings.HasPrefix(line, "annotate vm"):
				marked = true
			}
		}
		if !strings.Contains(got, strings.TrimPrefix(want, `"`)) || !marked {
			t.Errorf("%s writes %s, marks the desktops: %v; want %s", flags, got, marked, want)
		}
	}
	if _, err := runVDI("", "pool", "set", "desk", "--rule", "sound=off"); err == nil || !strings.Contains(err.Error(), "clipboard") {
		t.Errorf("an unknown rule: %v", err)
	}
}

func TestPoolSet_Allow(t *testing.T) {
	const deskGroups = `{"metadata":{"name":"corral-vdi-groups","namespace":"ns1","resourceVersion":"3"},"data":{"spec":"{\"version\":1,\"groups\":{\"design\":[\"alice\"],\"ops\":[]}}"}}`
	fake, _ := vdiFake(t)
	noPoolSettings(fake)
	fake.AddPrefixResponse("kubectl get vm -n ns1 -o json -l", fmt.Sprintf(poolVM, `,"corral.dev/vdi-mode":"ephemeral"`), nil)
	fake.AddPrefixResponse("kubectl get lease -n ns1 -l corral.dev/vdi-reserved", "", nil)
	fake.AddPrefixResponse("kubectl annotate vm desk-1 -n ns1 corral.dev/vdi-settings=true", "", nil)
	fake.AddPrefixResponse("kubectl patch configmap", "", nil)
	fake.AddPrefixResponse("kubectl get configmap corral-vdi-groups", deskGroups, nil)
	spec := `{"version":1,"allow":["alice","group:design"],"source":{"from":"desk-golden","mode":"ephemeral"}}`
	fake.AddPrefixResponse("kubectl get configmap corral-vdi-pool-desk", fmt.Sprintf(deskSettings, spec), nil)
	last := func() string { return strings.Join(fake.LastCall().Args, " ") }

	if out, err := runVDI("", "pool", "show", "desk"); err != nil || !strings.Contains(out, "alice\n") || !strings.Contains(out, "group:design\n") || strings.Contains(out, "everybody") {
		t.Errorf("show = %v\n%s", err, out)
	}
	out, err := runVDI("", "pool", "set", "desk", "--allow", "group:design", "--allow", "group:staff", "--allow", "bob")
	if err != nil || !strings.Contains(out, `"staff" is not on Corral's list`) || strings.Contains(out, `"design" is not`) {
		t.Errorf("set = %v\n%s", err, out)
	}
	wrote := false
	for _, c := range fake.Calls() {
		wrote = wrote || strings.Contains(strings.Join(c.Args, " "), `\"allow\":[\"group:design\",\"group:staff\",\"bob\"]`)
	}
	if !wrote {
		t.Error("the new list was not written")
	}
	if _, err := runVDI("", "pool", "set", "desk", "--everybody"); err != nil || !strings.HasPrefix(last(), "patch configmap corral-vdi-pool-desk") || strings.Contains(last(), "allow") {
		t.Errorf("--everybody = %v, %s", err, last())
	}
	before := len(fake.Calls())
	for _, args := range [][]string{{"--allow", ""}, {"--allow="}, {"--allow", "a,b"}, {"--allow", "Group:design"}, {"--allow", "alice", "--everybody"}} {
		if _, err := runVDI("", append([]string{"pool", "set", "desk"}, args...)...); err == nil {
			t.Errorf("%v is accepted", args)
		}
	}
	if len(fake.Calls()) != before {
		t.Error("a wrong entry reached the cluster")
	}

	if out, err := runVDI("", "group", "list"); err != nil || out != "design: alice\nops: nobody\n" {
		t.Errorf("group list = %q, %v", out, err)
	}
	if _, err := runVDI("", "group", "add", "new", "bob"); err != nil || !strings.Contains(last(), `\"new\":[\"bob\"]`) || !strings.Contains(last(), `"resourceVersion":"3"`) {
		t.Errorf("group add = %v, %s", err, last())
	}
	if _, err := runVDI("", "group", "remove", "design", "alice"); err != nil || !strings.Contains(last(), `\"design\":[]`) {
		t.Errorf("group remove = %v, %s", err, last())
	}
	fake.AddPrefixResponse("kubectl get configmap -n ns1 -l", `{"items":[`+fmt.Sprintf(deskSettings, spec)+`]}`, nil)
	if _, err := runVDI("", "group", "delete", "design"); err == nil {
		t.Error("deleted a group that a pool uses")
	}
	if _, err := runVDI("", "group", "delete", "ops"); err != nil || strings.Contains(last(), "ops") {
		t.Errorf("group delete = %v, %s", err, last())
	}
}

package vdi

import (
	"strings"
	"testing"
)

func scriptRepoint(t *testing.T, status string) func() []string {
	t.Helper()
	fake := withFake(t)
	member := strings.Replace(ephemeralVMJSON("devpool-1"), "Running", status, 1)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "-n", "corral-vms", "-o", "json", "-l", labelPool + "=devpool"}, `{"items":[`+member+`]}`, nil)
	fake.AddResponseKV("kubectl", []string{"get", "lease", "-n", "corral-vms", "-l", labelVDIMember, "-o", "json"},
		`{"items":[{"metadata":{"name":"corral-vdi-devpool-2","resourceVersion":"3","labels":{"corral.dev/vdi-pool":"devpool"},`+
			`"annotations":{"corral.dev/vdi-golden":"golden"}},"spec":{"holderIdentity":"alice"}}]}`, nil)
	fake.AddResponseKV("kubectl", []string{"create", "-f", "-"}, "", nil)
	fake.AddResponseKV("kubectl", []string{"get", "lease", "corral-vdi-devpool-2", "-n", "corral-vms", "-o", "json"}, `{"spec":{"holderIdentity":"alice"}}`, nil)
	fake.AddResponseKV("kubectl", []string{"get", "lease", "corral-vdi-devpool-1", "-n", "corral-vms", "-o", "json"},
		`{"metadata":{"name":"corral-vdi-devpool-1","resourceVersion":"1"},"spec":{"holderIdentity":"`+updateHolder+`"}}`, nil)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "devpool-1", "-n", "corral-vms", "--ignore-not-found", "-o", "json"},
		strings.Replace(member, `vdi-golden":"golden"`, `vdi-golden":"golden-2"`, 1), nil)
	scriptRecycle(fake)
	return func() []string {
		var calls []string
		for _, c := range fake.Calls() {
			calls = append(calls, strings.Join(c.Args, " ")+" "+c.Stdin)
		}
		return calls
	}
}

func TestRepointPool_RecreatesOnlyStoppedFreeMembers(t *testing.T) {
	for status, want := range map[string]bool{"Stopped": true, "Running": false} {
		t.Run(status, func(t *testing.T) {
			calls := scriptRepoint(t, status)
			if err := RepointPool("corral-vms", "devpool", "golden-2"); err != nil {
				t.Fatal(err)
			}
			all := strings.Join(calls(), "\n")
			for _, mark := range []string{
				"annotate vm devpool-1 -n corral-vms " + annoGolden + "=golden-2",
				`"corral.dev/vdi-golden":"golden-2"`, // the claim of an earlier failed recycle
			} {
				if !strings.Contains(all, mark) {
					t.Errorf("missing %q in:\n%s", mark, all)
				}
			}
			if got := strings.Contains(all, "delete vm devpool-1 "); got != want {
				t.Errorf("recreated = %v, want %v", got, want)
			}
		})
	}
}

func TestCheckRepoint(t *testing.T) {
	fake := withFake(t)
	list := []string{"get", "vm", "-n", "corral-vms", "-o", "json", "-l", labelPool + "=devpool"}
	for items, want := range map[string]string{
		"":                                  "pool not found",
		`{"metadata":{"name":"devpool-1"}}`: "persistent",
		ephemeralVMJSON("devpool-1"):        "",
	} {
		fake.AddResponseKV("kubectl", list, `{"items":[`+items+`]}`, nil)
		err := CheckRepoint("corral-vms", "devpool")
		if (want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), want)) {
			t.Errorf("CheckRepoint(%s) = %v, want %q", items, err, want)
		}
	}
}

package main

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/shell"
	"github.com/tuna-os/corral/pkg/vdi"
)

// vdiFake answers kubectl, and records what `corral` was asked to run.
func vdiFake(t *testing.T) (fake *shell.Fake, ran *[]string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	fake, ran = shell.NewFake(), new([]string)
	vdi.SetRunner(fake)
	oldRun := corralRun
	namespace = "ns1"
	corralRun = func(args ...string) error {
		*ran = append(*ran, strings.Join(args, " "))
		return nil
	}
	t.Cleanup(func() {
		vdi.SetRunner(shell.Real{})
		corralRun, namespace, assumeYes = oldRun, "", false
	})
	return fake, ran
}

func runVDI(stdin string, args ...string) (string, error) {
	var out bytes.Buffer
	c := rootCmd()
	c.PersistentPreRunE = nil // no context in tests
	c.SetArgs(append([]string{"-n", "ns1"}, args...))
	c.SetIn(strings.NewReader(stdin))
	c.SetOut(&out)
	c.SetErr(&out)
	c.SilenceUsage, c.SilenceErrors = true, true
	err := c.Execute()
	return out.String(), err
}

func called(fake *shell.Fake, part string) bool {
	for _, c := range fake.Calls() {
		if strings.Contains(c.Name+" "+strings.Join(c.Args, " "), part) {
			return true
		}
	}
	return false
}

func TestNextGoldenName(t *testing.T) {
	for _, tc := range []struct {
		current string
		taken   map[string]bool
		want    string
	}{
		{"desk-golden", map[string]bool{"desk-golden": true}, "desk-golden-2"},
		{"desk-golden", map[string]bool{}, "desk-golden-2"}, // the pool still names it
		{"mine", map[string]bool{"mine": true}, "desk-golden"},
		{"desk-golden-2", map[string]bool{"desk-golden": true, "desk-golden-2": true}, "desk-golden-3"},
	} {
		if got := vdi.NextGoldenName("desk", tc.current, tc.taken); got != tc.want {
			t.Errorf("in use %s, taken %v: got %s, want %s", tc.current, tc.taken, got, tc.want)
		}
	}
}

const poolVM = `{"items":[{"metadata":{"name":"desk-1","namespace":"ns1","labels":{"corral.dev/vdi-pool":"desk"%s},"annotations":{"corral.dev/vdi-golden":"desk-golden","corral.dev/vdi-home":"{\"size\":\"20Gi\"}"}}}]}`

func TestPoolUpdate_FailedBuildChangesNothing(t *testing.T) {
	fake, ran := vdiFake(t)
	fake.AddPrefixResponse("kubectl get vm -n ns1 -o json -l", fmt.Sprintf(poolVM, `,"corral.dev/vdi-mode":"ephemeral"`), nil)
	fake.AddPrefixResponse("kubectl get vm -n ns1 -o name", "virtualmachine.kubevirt.io/desk-golden", nil)
	fake.AddPrefixResponse("kubectl get vm desk-golden", `{"metadata":{"name":"desk-golden"},"spec":{"template":{"spec":{"domain":{"cpu":{"cores":6},"memory":{"guest":"12Gi"}}}}}}`, nil)
	corralRun = func(args ...string) error {
		*ran = append(*ran, strings.Join(args, " "))
		return errors.New("no space left")
	}
	_, err := runVDI("", "pool", "update", "desk", "--image", "bluefin")
	if err == nil || !strings.Contains(err.Error(), "did not change") {
		t.Fatalf("update = %v", err)
	}
	if len(*ran) != 1 || !strings.HasPrefix((*ran)[0], "bootc create desk-golden-2 --image bluefin -n ns1") || !strings.Contains((*ran)[0], "--cpu 6") || !strings.HasSuffix((*ran)[0], "--home-disk") {
		t.Errorf("ran %q", *ran)
	}
	for _, verb := range []string{"annotate", "label", "delete", "apply", "patch", "create", "replace"} {
		if called(fake, "kubectl "+verb) {
			t.Errorf("a failed build changed the pool: kubectl %s", verb)
		}
	}
}

func TestPoolUpdate_RefusesAPersistentPoolBeforeTheBuild(t *testing.T) {
	fake, ran := vdiFake(t)
	fake.AddPrefixResponse("kubectl get vm -n ns1 -o json -l", fmt.Sprintf(poolVM, ""), nil)
	if _, err := runVDI("", "pool", "update", "desk", "--image", "bluefin"); !errors.Is(err, vdi.ErrPersistentPool) || len(*ran) != 0 {
		t.Fatalf("update = %v, ran %q", err, *ran)
	}
}

func TestPoolCreate_HomeSizeIsCheckedFirst(t *testing.T) {
	_, ran := vdiFake(t)
	for _, args := range [][]string{{"--home-size", "20"}, {"--home-storage-class", "fast"}} {
		if _, err := runVDI("", append([]string{"pool", "create", "desk", "--image", "bluefin"}, args...)...); err == nil || len(*ran) != 0 {
			t.Errorf("%v: %v, ran %q", args, err, *ran)
		}
	}
}

const homePVCs = `{"items":[{"metadata":{"name":"corral-home-0a","namespace":"ns1","uid":"u1","resourceVersion":"7","labels":{"corral.dev/vdi-home":"true","corral.dev/vdi-home-pool":"desk"},"annotations":{"corral.dev/vdi-home-owner":"alice"}},"spec":{"resources":{"requests":{"storage":"20Gi"}}}}]}`

func TestHomeCommands(t *testing.T) {
	fake, _ := vdiFake(t)
	fake.AddPrefixResponse("kubectl get pvc -n ns1 -l", homePVCs, nil)
	fake.AddPrefixResponse("kubectl get pvc corral-home-0a", strings.TrimSuffix(strings.TrimPrefix(homePVCs, `{"items":[`), `]}`), nil)
	fake.AddPrefixResponse("kubectl get vm,vmi", `{"items":[]}`, nil)
	fake.AddPrefixResponse("kubectl delete --raw", "", nil)

	if out, err := runVDI("", "home", "list"); err != nil || !strings.Contains(out, "corral-home-0a") || !strings.Contains(out, "alice") {
		t.Fatalf("list = %q, %v", out, err)
	}
	if _, err := runVDI("y\n", "home", "delete", "corral-home-0a"); err == nil || called(fake, "delete --raw") {
		t.Fatalf("deleted without the name: %v", err)
	}
	if _, err := runVDI("", "home", "delete", "database", "-y"); !errors.Is(err, vdi.ErrNoHome) || called(fake, "delete --raw") {
		t.Fatalf("delete of a PVC that is no home disk = %v", err)
	}
	if _, err := runVDI("corral-home-0a\n", "home", "delete", "corral-home-0a"); err != nil || !called(fake, "delete --raw") {
		t.Fatalf("delete = %v", err)
	}
}

func TestPoolCreate_Accounts(t *testing.T) {
	fake, ran := vdiFake(t)
	noPoolSettings(fake)
	fake.AddPrefixResponse("kubectl get vm -n ns1 -o name", "", nil)
	if _, err := runVDI("", "pool", "create", "desk", "--image", "bluefin", "--everybody", "--accounts"); !errors.Is(err, vdi.ErrAccountsPersistent) || len(*ran) != 0 {
		t.Errorf("a persistent pool: %v, ran %q", err, *ran)
	}
	stop := errors.New("stop here")
	corralRun = func(args ...string) error {
		*ran = append(*ran, strings.Join(args, " "))
		return stop
	}
	if _, err := runVDI("", "pool", "create", "desk", "--image", "bluefin", "--everybody", "--accounts", "--ephemeral"); !errors.Is(err, stop) {
		t.Fatal(err)
	}
	if len(*ran) != 1 || !strings.HasSuffix((*ran)[0], " --session-disk") {
		t.Errorf("ran %q", *ran)
	}
}

func TestPoolUpdate_KeepsAccounts(t *testing.T) {
	fake, ran := vdiFake(t)
	pool := strings.Replace(fmt.Sprintf(poolVM, `,"corral.dev/vdi-mode":"ephemeral"`), `"annotations":{`, `"annotations":{"corral.dev/vdi-accounts":"true",`, 1)
	fake.AddPrefixResponse("kubectl get vm -n ns1 -o json -l", pool, nil)
	fake.AddPrefixResponse("kubectl get vm -n ns1 -o name", "virtualmachine.kubevirt.io/desk-golden", nil)
	fake.AddPrefixResponse("kubectl get vm desk-golden", `{"metadata":{"name":"desk-golden"}}`, nil)
	corralRun = func(args ...string) error {
		*ran = append(*ran, strings.Join(args, " "))
		return errors.New("stop here")
	}
	if _, err := runVDI("", "pool", "update", "desk", "--image", "bluefin"); err == nil || len(*ran) != 1 || !strings.HasSuffix((*ran)[0], " --home-disk --session-disk") {
		t.Errorf("update = %v, ran %q", err, *ran)
	}
}

func TestPoolUpdate_Try(t *testing.T) {
	fake, _ := vdiFake(t)
	fake.AddPrefixResponse("kubectl get vm -n ns1 -o json -l", fmt.Sprintf(poolVM, `,"corral.dev/vdi-mode":"ephemeral"`), nil)
	if _, err := runVDI("", "pool", "update", "desk", "--from", "new", "--try", "5s"); err == nil || !strings.Contains(err.Error(), "a minute or more") {
		t.Errorf("a try that is too short: %v", err)
	}
	fake.AddPrefixResponse("kubectl get vm new -n", `{"metadata":{"name":"new"}}`, nil)
	fake.AddPrefixResponse("kubectl get vm new-try", "", errors.New("the API server is away"))
	if _, err := runVDI("", "pool", "update", "desk", "--from", "new", "--try", "5m"); err == nil || !strings.Contains(err.Error(), "did not change") {
		t.Errorf("a try that fails: %v", err)
	}
	for _, verb := range []string{"annotate", "label", "delete", "apply", "patch"} {
		if called(fake, "kubectl "+verb) {
			t.Errorf("the pool changed: kubectl %s", verb)
		}
	}
}

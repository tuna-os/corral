package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/vdi"
)

func (f *vdiFixture) newImage(t *testing.T, path, login, body string, header http.Header) (int, string) {
	t.Helper()
	req, err := http.NewRequest("POST", f.Server.URL+path, bytes.NewReader([]byte(body)))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range header {
		req.Header[k] = v
	}
	if login != "" {
		req.Header.Set("Tailscale-User-Login", login)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var answer map[string]string
	if err := json.NewDecoder(resp.Body).Decode(&answer); err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, answer["task"]
}

func TestVDINewImage(t *testing.T) {
	const root, alice, path = "root@example.com", "alice@example.com", "/api/vdi/pools/vm/vdi/lab/image"
	f := newVDIFixture(t)
	f.cluster.AddPool(vdi.PoolRef{Kind: vdi.PoolKindVM, Namespace: "vdi", Name: "lab"}, vdi.PoolModeEphemeral, 1)
	can, build := canBuildTemplate, buildTemplate
	t.Cleanup(func() { canBuildTemplate, buildTemplate = can, build })
	canBuildTemplate = func() bool { return false }

	for login, want := range map[string]int{"": 401, alice: 403, root: 200} {
		if code := f.do(t, "GET", path, login, nil, nil); code != want {
			t.Errorf("%q reads: HTTP %d, want %d", login, code, want)
		}
	}
	for _, c := range []struct {
		what, path, login, body string
		header                  http.Header
		want                    int
	}{
		{"alice", path, alice, `{"from":"new"}`, nil, 403},
		{"another site", path, root, `{"from":"new"}`, http.Header{"Sec-Fetch-Site": {"cross-site"}}, 403},
		{"a persistent pool", "/api/vdi/pools/vm/vdi/desk/image", root, `{"from":"new"}`, nil, 409},
		{"no such pool", "/api/vdi/pools/vm/vdi/nope/image", root, `{"from":"new"}`, nil, 404},
		{"nothing", path, root, `{}`, nil, 400},
		{"both", path, root, `{"from":"new","image":"bluefin"}`, nil, 400},
		{"a flag", path, root, `{"from":"--all"}`, nil, 400},
		{"a field that is not there", path, root, `{"from":"new","size":3}`, nil, 400},
		{"no plugin", path, root, `{"image":"bluefin"}`, nil, 400},
	} {
		if code, task := f.newImage(t, c.path, c.login, c.body, c.header); code != c.want || task != "" {
			t.Errorf("%s: HTTP %d, want %d", c.what, code, c.want)
		}
	}

	canBuildTemplate = func() bool { return true }
	began, goOn := make(chan string), make(chan error)
	buildTemplate = func(b vdi.TemplateBuild, log io.Writer) error {
		if _, err := fmt.Fprintln(log, "a line of the build"); err != nil {
			return err
		}
		began <- b.Image
		return <-goOn
	}
	pool := func(login string) vdi.PoolStatus {
		var pools []vdi.PoolStatus
		f.do(t, "GET", "/api/vdi/pools", login, nil, &pools)
		for _, p := range pools {
			if p.Name == "lab" {
				return p
			}
		}
		t.Fatal("no pool")
		return vdi.PoolStatus{}
	}
	for _, fault := range []error{errors.New("no room"), nil} {
		code, id := f.newImage(t, path, root, `{"image":"bluefin","try":true}`, nil)
		if code != 202 || <-began != "bluefin" {
			t.Fatalf("HTTP %d", code)
		}
		if run := pool(root).NewImage; run == nil || run.Step != vdi.StepBuild || run.Template != "lab-golden-2" || run.Error != "" {
			t.Errorf("while it builds: %+v", run)
		}
		if run := pool(alice).NewImage; run != nil {
			t.Errorf("alice sees %+v", run)
		}
		if code, _ := f.newImage(t, path, root, `{"from":"new"}`, nil); code != 409 {
			t.Errorf("a second one: HTTP %d", code)
		}
		goOn <- fault
		task, ok := tasks.get(id)
		if !ok {
			t.Fatal("no task")
		}
		task.wait()
		run := pool(root).NewImage
		if (fault == nil) != (run == nil) || run != nil && run.Error != fault.Error() {
			t.Errorf("after %v: %+v", fault, run)
		}
		if log := fmt.Sprint(task.snapshot()); !strings.Contains(log, "a line of the build") {
			t.Errorf("log: %s", log)
		}
	}
	var now vdi.ImageNow
	if f.do(t, "GET", path, root, nil, &now); now.Template != "lab-golden-2" || !now.CanBuild {
		t.Errorf("%+v", now)
	}
}

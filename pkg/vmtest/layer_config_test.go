package vmtest

import (
	"testing"

	"github.com/tuna-os/corral/pkg/image/build"
)

func testSpec() *Spec {
	spec := &Spec{
		Bootc:        "quay.io/fedora/fedora-bootc:41",
		RootPassword: "rootpw",
		Users: []User{{
			Name:              "tester",
			Password:          "hunter2",
			Sudo:              true,
			Groups:            []string{"video"},
			SSHAuthorizedKeys: []string{"ssh-ed25519 AAAAtester tester@example"},
		}},
		Packages: []string{"jq", "htop"},
		ExtraRun: []string{"dnf config-manager --set-enabled crb"},
		Files:    []File{{Path: "/etc/corral-test.conf", Content: "hello\n", Mode: "0600"}},
		Provision: []Provision{
			{Mode: ImageMode, Script: "echo built-at-build-time"},
			{Mode: "system", Script: "systemctl is-active sshd"},
		},
	}
	spec.WithDefaults()
	return spec
}

// The manifest-to-build boundary must keep every field, and split provision
// scripts by when they run.
func TestBuildRequest(t *testing.T) {
	spec := testSpec()
	spec.Name = "gate"
	spec.Sudo = true
	spec.LayerEngine = build.EngineRemora

	req := spec.buildRequest()
	if req.Name != "gate" || req.Base != spec.Bootc || !req.Sudo || req.Engine != build.EngineRemora {
		t.Errorf("request = %+v, want the spec's name, image, sudo and engine", req)
	}
	config := req.Config
	if config.RootPassword != "rootpw" || len(config.Users) != 1 || config.Users[0].Name != "tester" ||
		!config.Users[0].Sudo || len(config.Users[0].SSHAuthorizedKeys) != 1 {
		t.Errorf("users or root password lost: %+v", config)
	}
	if len(config.Packages) != 2 || len(config.ExtraRun) != 1 {
		t.Errorf("packages or extra run lost: %+v", config)
	}
	if len(config.Files) != 1 || config.Files[0].Mode != "0600" || config.Files[0].Content != "hello\n" {
		t.Errorf("files lost: %+v", config.Files)
	}
	if len(config.ImageScripts) != 1 || config.ImageScripts[0] != "echo built-at-build-time" {
		t.Errorf("image scripts = %q, want the image-mode provision only", config.ImageScripts)
	}
	if len(config.BootScripts) != 1 || config.BootScripts[0] != "systemctl is-active sshd" {
		t.Errorf("boot scripts = %q, want the system-mode provision only", config.BootScripts)
	}
	if !build.NeedsLayer(config) || !spec.needsLayer() {
		t.Error("a spec with users, packages and hooks needs a layer")
	}
}

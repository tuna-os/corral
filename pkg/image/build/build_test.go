package build

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/image/layer"
	"github.com/tuna-os/corral/pkg/shell"
)

const testBase = "quay.io/fedora/fedora-bootc:41"

// testRequest asks for every kind of layer content: an account, a root
// password, packages, an extra RUN line, an overlay file, and one script for
// each of build time and boot time.
func testRequest() Request {
	return Request{
		Name:   "test",
		Base:   testBase,
		Engine: EngineAuto,
		Config: &layer.LayerConfig{
			RootPassword: "rootpw",
			Users: []layer.User{{
				Name:              "tester",
				Password:          "hunter2",
				Sudo:              true,
				Groups:            []string{"video"},
				SSHAuthorizedKeys: []string{"ssh-ed25519 AAAAtester tester@example"},
			}},
			Packages:     []string{"jq", "htop"},
			ExtraRun:     []string{"dnf config-manager --set-enabled crb"},
			Files:        []layer.File{{Path: "/etc/corral-test.conf", Content: "hello\n", Mode: "0600"}},
			ImageScripts: []string{"echo built-at-build-time"},
			BootScripts:  []string{"systemctl is-active sshd"},
		},
	}
}

func TestDerivedTag(t *testing.T) {
	if got := DerivedTag("gate"); got != "localhost/corral-vmtest/gate:latest" {
		t.Errorf("DerivedTag = %q", got)
	}
}

func TestNeedsLayer(t *testing.T) {
	if NeedsLayer(nil) || NeedsLayer(&layer.LayerConfig{}) {
		t.Error("an empty config changes nothing, so it needs no layer")
	}
	for name, config := range map[string]*layer.LayerConfig{
		"user":          {Users: []layer.User{{Name: "tester"}}},
		"root password": {RootPassword: "rootpw"},
		"package":       {Packages: []string{"jq"}},
		"extra run":     {ExtraRun: []string{"true"}},
		"file":          {Files: []layer.File{{Path: "/etc/x", Content: "x"}}},
		"image script":  {ImageScripts: []string{"true"}},
		"boot script":   {BootScripts: []string{"true"}},
	} {
		if !NeedsLayer(config) {
			t.Errorf("%s: should need a layer", name)
		}
	}
}

// fakeRunner installs a scriptable runner and restores the real one after.
func fakeRunner(t *testing.T) *shell.Fake {
	t.Helper()
	fake := shell.NewFake()
	SetRunner(fake)
	t.Cleanup(func() { SetRunner(shell.Real{}) })
	return fake
}

// fakeLookPath answers binary lookups for the length of one test.
func fakeLookPath(t *testing.T, found map[string]bool) {
	t.Helper()
	original := lookPath
	t.Cleanup(func() { SetLookPath(original) })
	SetLookPath(func(name string) (string, error) {
		if found[name] {
			return "/fake/bin/" + name, nil
		}
		return "", errors.New("not installed: " + name)
	})
}

// noRemora makes every binary lookup fail, so the builtin engine is chosen.
func noRemora(t *testing.T) {
	t.Helper()
	fakeLookPath(t, nil)
}

func TestBuildLayer_NothingToLayer(t *testing.T) {
	// The published image must be tested exactly as published when the request
	// asks for no customisation — no derived image, no podman at all.
	fake := fakeRunner(t)
	req := Request{Name: "test", Base: testBase, Engine: EngineAuto, Config: &layer.LayerConfig{}}

	layered, err := BuildLayer(req, "ssh-ed25519 AAAA", t.TempDir(), nil)
	if err != nil {
		t.Fatalf("BuildLayer: %v", err)
	}
	if layered.Derived {
		t.Error("nothing was asked for, so nothing should be derived")
	}
	if layered.Image != req.Base {
		t.Errorf("image = %q, want the reference under test", layered.Image)
	}
	if len(fake.Calls()) != 0 {
		t.Errorf("expected no commands, ran %d", len(fake.Calls()))
	}
}

func TestBuildLayer_BuiltinEngine(t *testing.T) {
	fake := fakeRunner(t)
	noRemora(t)
	fake.AddPrefixResponse("podman pull", "", nil)
	fake.AddPrefixResponse("podman create", "cafef00d\n", nil)
	fake.AddPrefixResponse("podman cp cafef00d:/usr/bin/dnf", "", nil)
	fake.AddPrefixResponse("podman cp", "", errors.New("no such file"))
	fake.AddPrefixResponse("podman rm", "", nil)
	fake.AddPrefixResponse("podman build", "", nil)

	req := testRequest()
	req.Name = "gate"
	dir := t.TempDir()

	layered, err := BuildLayer(req, "ssh-ed25519 AAAA", dir, nil)
	if err != nil {
		t.Fatalf("BuildLayer: %v", err)
	}
	if !layered.Derived || layered.Engine != EngineBuiltin {
		t.Errorf("layered = %+v, want a builtin-derived image", layered)
	}
	if layered.Image != DerivedTag("gate") {
		t.Errorf("image = %q, want %q", layered.Image, DerivedTag("gate"))
	}
	if layered.PackageManager != "dnf" {
		t.Errorf("package manager = %q, want dnf", layered.PackageManager)
	}

	// The Containerfile is an artifact: it is the record of what was added.
	data, err := os.ReadFile(filepath.Join(dir, "Containerfile"))
	if err != nil {
		t.Fatalf("reading the generated Containerfile: %v", err)
	}
	if !strings.Contains(string(data), "FROM "+req.Base) {
		t.Errorf("the Containerfile does not build on the image under test:\n%s", data)
	}

	// The build context must preserve content and script timing.
	for path, want := range map[string]string{
		"build_files/10-corral-accounts.sh":        "corral_adduser 'tester' '/bin/bash' 'video'",
		"build_files/20-corral-services.sh":        "PasswordAuthentication yes",
		"build_files/50-corral-provision-01.sh":    "echo built-at-build-time",
		"system_files/usr/libexec/corral-postboot": "systemctl is-active sshd",
		"system_files/etc/corral-test.conf":        "hello\n",
	} {
		content, err := os.ReadFile(filepath.Join(dir, path))
		if err != nil || !strings.Contains(string(content), want) {
			t.Errorf("%s: want %q, got %q (error %v)", path, want, content, err)
		}
		if strings.Contains(string(content), "rootpw") || strings.Contains(string(content), "hunter2") {
			t.Errorf("%s contains a plaintext password", path)
		}
		if strings.Contains(path, "corral-postboot") && strings.Contains(string(content), "echo built-at-build-time") {
			t.Error("image provision script leaked into the boot hook")
		}
	}
	info, err := os.Stat(filepath.Join(dir, "system_files/etc/corral-test.conf"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("overlay file mode = %o, want 0600", info.Mode().Perm())
	}
	for _, want := range []string{"dnf -y install jq htop", "dnf config-manager --set-enabled crb"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("Containerfile lost %q", want)
		}
	}

	// And the build was told where the context is.
	var built bool
	for _, call := range fake.Calls() {
		if call.Name == "podman" && len(call.Args) > 0 && call.Args[0] == "build" {
			built = true
			if !strings.Contains(strings.Join(call.Args, " "), dir) {
				t.Errorf("podman build did not get the context directory: %v", call.Args)
			}
		}
	}
	if !built {
		t.Error("podman build never ran")
	}
}

func TestBuildLayer_RemoraEngine(t *testing.T) {
	fake := fakeRunner(t)
	fakeLookPath(t, map[string]bool{"remora": true})

	dir := t.TempDir()
	fake.AddPrefixResponse("podman pull", "", nil)
	fake.AddPrefixResponse("podman create", "abc123\n", nil)
	fake.AddPrefixResponse("podman cp abc123:/usr/bin/dnf", "", nil)
	fake.AddPrefixResponse("podman cp", "", errors.New("no such file"))
	fake.AddPrefixResponse("podman rm", "", nil)
	fake.AddPrefixResponse("podman build", "", nil)
	// remora writes the Containerfile; the fake has to do that part too,
	// because the code checks that it appeared.
	fake.AddPrefixResponse("remora generate", "generated", nil)

	req := testRequest()
	req.Engine = EngineRemora

	// First: remora ran but produced nothing, so the run falls back rather
	// than failing — remora is the richer generator, not a required one.
	layered, err := BuildLayer(req, "ssh-ed25519 AAAA", dir, nil)
	if err != nil {
		t.Fatalf("BuildLayer: %v", err)
	}
	if layered.Engine != EngineBuiltin {
		t.Errorf("engine = %q, want a fallback to builtin when remora writes no Containerfile", layered.Engine)
	}
	// The manifest it would have consumed is still written, and names the base
	// and the package manager so remora does not probe the image again.
	manifest, err := os.ReadFile(filepath.Join(dir, "remora.yaml"))
	if err != nil {
		t.Fatalf("reading remora.yaml: %v", err)
	}
	if !strings.Contains(string(manifest), "package_manager: dnf") {
		t.Errorf("the manifest should name the detected package manager:\n%s", manifest)
	}
}

func TestBuildLayer_PackagesNeedAPackageManager(t *testing.T) {
	fake := fakeRunner(t)
	noRemora(t)
	fake.AddPrefixResponse("podman pull", "", nil)
	fake.AddPrefixResponse("podman create", "deadbeef\n", nil)
	fake.AddPrefixResponse("podman cp", "", errors.New("no such file"))
	fake.AddPrefixResponse("podman rm", "", nil)

	req := Request{Name: "test", Base: "example.com/mystery:1", Engine: EngineAuto,
		Config: &layer.LayerConfig{Packages: []string{"jq"}}}
	_, err := BuildLayer(req, "", t.TempDir(), nil)
	if err == nil {
		t.Fatal("expected an error: packages were requested and nothing can install them")
	}
	if !strings.Contains(err.Error(), "cannot tell how") {
		t.Errorf("error should say what it could not determine: %v", err)
	}
}

func TestBuildLayer_NoPackagesSurvivesUnknownBase(t *testing.T) {
	// A base with no recognised package manager is fine as long as the
	// request wants no packages — accounts and hooks need no package manager.
	fake := fakeRunner(t)
	noRemora(t)
	fake.AddPrefixResponse("podman pull", "", nil)
	fake.AddPrefixResponse("podman create", "deadbeef\n", nil)
	fake.AddPrefixResponse("podman cp", "", errors.New("no such file"))
	fake.AddPrefixResponse("podman rm", "", nil)
	fake.AddPrefixResponse("podman build", "", nil)

	req := Request{Name: "test", Base: "example.com/mystery:1", Engine: EngineAuto,
		Config: &layer.LayerConfig{Users: []layer.User{{Name: "tester"}}}}
	layered, err := BuildLayer(req, "", t.TempDir(), nil)
	if err != nil {
		t.Fatalf("BuildLayer: %v", err)
	}
	if !layered.Derived {
		t.Error("a user was requested, so a layer was needed")
	}
}

func TestBuildLayer_PullFailureIsReported(t *testing.T) {
	fake := fakeRunner(t)
	noRemora(t)
	fake.AddPrefixResponse("podman pull", "unknown: manifest unknown", errors.New("exit 125"))

	_, err := BuildLayer(testRequest(), "", t.TempDir(), nil)
	if err == nil {
		t.Fatal("expected the pull failure to fail the layer")
	}
	if !strings.Contains(err.Error(), "manifest unknown") {
		t.Errorf("the error should carry podman's own message: %v", err)
	}
}

func TestDetectPackageManager(t *testing.T) {
	for _, tc := range []struct{ probe, want string }{
		{probe: "/usr/bin/dnf", want: "dnf"},
		{probe: "/usr/bin/apt-get", want: "apt"},
		{probe: "/sbin/apk", want: "apk"},
		{probe: "/usr/bin/pacman", want: "pacman"},
		{probe: "/usr/bin/zypper", want: "zypper"},
	} {
		fake := fakeRunner(t)
		fake.AddPrefixResponse("podman create", "container1\n", nil)
		fake.AddPrefixResponse("podman cp container1:"+tc.probe, "", nil)
		fake.AddPrefixResponse("podman cp", "", errors.New("no such file"))
		fake.AddPrefixResponse("podman rm", "", nil)

		pm, err := DetectPackageManager("some/image", false)
		if err != nil {
			t.Errorf("%s: %v", tc.want, err)
			continue
		}
		if pm.Name != tc.want {
			t.Errorf("detected %q, want %q", pm.Name, tc.want)
		}
	}
}

func TestDetectPackageManager_RemovesTheProbeContainer(t *testing.T) {
	fake := fakeRunner(t)
	fake.AddPrefixResponse("podman create", "probe-container\n", nil)
	fake.AddPrefixResponse("podman cp probe-container:/usr/bin/dnf", "", nil)
	fake.AddPrefixResponse("podman cp", "", errors.New("no such file"))
	fake.AddPrefixResponse("podman rm", "", nil)

	if _, err := DetectPackageManager("some/image", false); err != nil {
		t.Fatalf("DetectPackageManager: %v", err)
	}
	var removed bool
	for _, call := range fake.Calls() {
		if strings.Contains(strings.Join(call.Args, " "), "rm -f probe-container") {
			removed = true
		}
	}
	if !removed {
		t.Error("the probe container must be removed, or a run leaks one per attempt")
	}
}

func TestPodmanCmd_Sudo(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root, where sudo is not used")
	}
	name, args := podmanCmd(true, "build", ".")
	if name != "sudo" || args[0] != "-n" || args[1] != "podman" {
		t.Errorf("sudo invocation = %s %v", name, args)
	}
	name, args = podmanCmd(false, "build", ".")
	if name != "podman" || args[0] != "build" {
		t.Errorf("plain invocation = %s %v", name, args)
	}
}

func TestLastLine(t *testing.T) {
	if got := lastLine("a\nb\nc\n"); got != "c" {
		t.Errorf("lastLine = %q", got)
	}
	if got := lastLine("only"); got != "only" {
		t.Errorf("lastLine = %q", got)
	}
}

func TestCommandOutput_PrefersTheCommandsOwnMessage(t *testing.T) {
	if got := commandOutput([]byte(" real reason \n"), errors.New("exit 1")); got != "real reason" {
		t.Errorf("commandOutput = %q", got)
	}
	if got := commandOutput(nil, errors.New("exit 1")); got != "exit 1" {
		t.Errorf("commandOutput = %q", got)
	}
}

// A locally built image is already local. Pulling it is the one way to fail:
// podman reads `localhost/` as a registry and dials https://localhost/v2/.
//
// The bug this pins: `corral vmtest` against an image the CI job just built
// worked until the spec asked for a user, a package or a hook — the fields
// that need a layer — and then died with a network error naming a registry
// nobody meant to contact.
func TestBuildLayer_DoesNotPullALocalReference(t *testing.T) {
	for _, ref := range []string{
		"localhost/bluefin-compass:ci",
		"containers-storage:localhost/bluefin-compass:ci",
	} {
		fake := fakeRunner(t)
		noRemora(t)
		fake.AddPrefixResponse("podman image exists", "", nil)
		fake.AddPrefixResponse("podman create", "cafef00d\n", nil)
		fake.AddPrefixResponse("podman cp cafef00d:/usr/bin/dnf", "", nil)
		fake.AddPrefixResponse("podman cp", "", errors.New("no such file"))
		fake.AddPrefixResponse("podman rm", "", nil)
		fake.AddPrefixResponse("podman build", "", nil)
		// Any pull at all is the failure, so make one fail the way podman does.
		fake.AddPrefixResponse("podman pull", "", errors.New(
			`pinging container registry localhost: dial tcp [::1]:443: connect: connection refused`))

		req := testRequest()
		req.Base = ref
		if _, err := BuildLayer(req, "ssh-ed25519 AAAA", t.TempDir(), nil); err != nil {
			t.Fatalf("%s: BuildLayer: %v", ref, err)
		}
		for _, call := range fake.Calls() {
			if call.Name == "podman" && len(call.Args) > 0 && call.Args[0] == "pull" {
				t.Errorf("%s: the layer builder pulled a local reference: %v", ref, call.Args)
			}
		}
	}
}

// A local tag that is not in storage has to say so. Left to podman it becomes
// a TLS dial failure, which sends the reader looking for a network problem
// they do not have.
func TestBuildLayer_LocalReferenceMustExist(t *testing.T) {
	fake := fakeRunner(t)
	noRemora(t)
	fake.AddPrefixResponse("podman image exists", "", errors.New("exit status 1"))

	req := testRequest()
	req.Base = "localhost/typo:ci"
	_, err := BuildLayer(req, "ssh-ed25519 AAAA", t.TempDir(), nil)
	if err == nil {
		t.Fatal("expected an error for a local reference that is not in storage")
	}
	if !strings.Contains(err.Error(), "not in local podman storage") {
		t.Errorf("the error should name the real problem: %v", err)
	}
}

// A pull that fails over an image already in storage is a network problem,
// not a missing image — the offline-runner case.
func TestBuildLayer_KeepsAStoredImageWhenThePullFails(t *testing.T) {
	fake := fakeRunner(t)
	noRemora(t)
	fake.AddPrefixResponse("podman pull", "", errors.New("no route to host"))
	fake.AddPrefixResponse("podman image exists", "", nil)
	fake.AddPrefixResponse("podman create", "cafef00d\n", nil)
	fake.AddPrefixResponse("podman cp cafef00d:/usr/bin/dnf", "", nil)
	fake.AddPrefixResponse("podman cp", "", errors.New("no such file"))
	fake.AddPrefixResponse("podman rm", "", nil)
	fake.AddPrefixResponse("podman build", "", nil)

	layered, err := BuildLayer(testRequest(), "ssh-ed25519 AAAA", t.TempDir(), nil)
	if err != nil {
		t.Fatalf("a stored image should survive a failed pull: %v", err)
	}
	if !layered.Derived {
		t.Error("the layer should still have been built")
	}
}

// A bootc OS image ships no CMD and no ENTRYPOINT, and `podman create` refuses
// such an image outright. That rejected the Universal Blue family — the images
// this probe was written for. The container is never started, so a placeholder
// argv is enough.
func TestDetectPackageManager_CreatesWithACommand(t *testing.T) {
	fake := fakeRunner(t)
	fake.AddPrefixResponse("podman create", "cafef00d\n", nil)
	fake.AddPrefixResponse("podman cp cafef00d:/usr/bin/dnf", "", nil)
	fake.AddPrefixResponse("podman cp", "", errors.New("no such file"))
	fake.AddPrefixResponse("podman rm", "", nil)

	if _, err := DetectPackageManager("ghcr.io/ublue-os/bluefin:stable", false); err != nil {
		t.Fatalf("DetectPackageManager: %v", err)
	}
	var created *shell.Call
	for i, call := range fake.Calls() {
		if call.Name == "podman" && len(call.Args) > 0 && call.Args[0] == "create" {
			created = &fake.Calls()[i]
		}
	}
	if created == nil {
		t.Fatal("podman create never ran")
	}
	// The image is the second argument; anything after it is the placeholder.
	if len(created.Args) < 3 {
		t.Fatalf("podman create got no command after the image: %v", created.Args)
	}
	if created.Args[len(created.Args)-1] != probeCommand[len(probeCommand)-1] {
		t.Errorf("the placeholder argv is missing: %v", created.Args)
	}
}

package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const fingerprint = "0000000000000000000000000000000000000000000000000000000000000000"

func execute(args ...string) error {
	cmd := newRootCmd()
	cmd.SetArgs(args)
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	return cmd.Execute()
}

func env(t *testing.T) {
	t.Setenv("CORRAL_SUNSHINE_USER", "admin")
	t.Setenv("CORRAL_SUNSHINE_PASSWORD", "hunter2-password")
	t.Setenv("CORRAL_SUNSHINE_FINGERPRINT", fingerprint)
}

func TestMissingMoonlightIsAClearError(t *testing.T) {
	env(t)
	t.Setenv("PATH", t.TempDir())
	err := execute("stream", "vm.example")
	if err == nil || !strings.Contains(err.Error(), "install Moonlight") {
		t.Fatalf("err = %v", err)
	}
}

func TestMissingSettingsAreNamed(t *testing.T) {
	for _, name := range []string{"CORRAL_SUNSHINE_USER", "CORRAL_SUNSHINE_PASSWORD", "CORRAL_SUNSHINE_FINGERPRINT"} {
		env(t)
		t.Setenv(name, "")
		if err := execute("stream", "vm.example"); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("without %s: err = %v", name, err)
		}
	}
}

// The password reaches moonlight neither as an argument nor in its environment.
func TestMoonlightNeverSeesThePassword(t *testing.T) {
	env(t)
	dir := t.TempDir()
	record := filepath.Join(dir, "record")
	bin := filepath.Join(dir, "moonlight")
	script := "#!/bin/sh\necho \"$@\" >>" + record + "\nenv >>" + record + "\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	// "list" succeeds, so the host counts as paired and the stream starts.
	if err := execute("stream", "vm.example", "--moonlight", bin); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), "stream vm.example Desktop\n") {
		t.Errorf("moonlight was not asked to stream:\n%s", got)
	}
	if strings.Contains(string(got), "hunter2-password") {
		t.Error("moonlight saw the password")
	}
}

func TestAPIAddress(t *testing.T) {
	for host, want := range map[string]string{
		"vm.example":       "vm.example:47990",
		"vm.example:48989": "vm.example:48990",
		"fd00::1":          "[fd00::1]:47990",
		"[fd00::1]:48989":  "[fd00::1]:48990",
	} {
		if got, err := apiAddress(host); err != nil || got != want {
			t.Errorf("apiAddress(%q) = %q, %v, want %q", host, got, err, want)
		}
	}
	for _, host := range []string{"", "-h", "vm:http"} {
		if _, err := apiAddress(host); err == nil {
			t.Errorf("apiAddress(%q) accepted it", host)
		}
	}
}

// A cancelled setup stops ssh, even when a child of ssh keeps its output open.
func TestCancelStopsSSH(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte("#!/bin/sh\nsleep 20\n:\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := (sshGuest{}).Run(ctx, "true", ""); err == nil {
		t.Error("no error")
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("ran for %s after it was cancelled", d)
	}
}

// setup runs ssh with no password in any argument, and stream then needs no
// CORRAL_SUNSHINE_* variable.
func TestSetupThenStreamUsesTheSavedSettings(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
	dir := t.TempDir()
	record, stdin := filepath.Join(dir, "record"), filepath.Join(dir, "stdin")
	write := func(name, script string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write("virtctl", "exit 0\n")
	write("ssh", "echo \"$@\" >>"+record+"\ncase \"$*\" in\n"+
		"*os-release*) printf 'id=fedora\\ndnf=1\\nsudo=1\\n';;\n"+
		"*--creds*) cat >"+stdin+";;\n"+
		"*fingerprint=*) echo fingerprint="+fingerprint+";;\nesac\n")
	write("moonlight", "echo \"$@\" >>"+record+"\n")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(dir, "cache"))
	t.Setenv("CORRAL_KUBE_CONTEXT", "lab")
	for _, name := range []string{"CORRAL_SUNSHINE_USER", "CORRAL_SUNSHINE_PASSWORD", "CORRAL_SUNSHINE_FINGERPRINT"} {
		t.Setenv(name, "")
	}

	var out strings.Builder
	cmd := newRootCmd()
	cmd.SetArgs([]string{"setup", "games", "--user", "player", "-n", "vms"})
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if want := "corral sunshine stream <address of the VM> --vm games --namespace vms"; !strings.Contains(out.String(), want) {
		t.Errorf("no next command:\n%s", out.String())
	}
	password, err := os.ReadFile(stdin)
	if err != nil || len(strings.TrimSpace(string(password))) < 20 {
		t.Fatalf("no password on stdin: %v", err)
	}
	if err := execute("stream", "vm.example", "--vm", "games", "-n", "vms", "--moonlight", filepath.Join(dir, "moonlight")); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), "stream vm.example Desktop\n") || !strings.Contains(string(got), "User=player") {
		t.Errorf("commands:\n%s", got)
	}
	if strings.Contains(out.String()+string(got), strings.TrimSpace(string(password))) {
		t.Error("the password is in an argument or in the output")
	}
	// Another VM of the same name elsewhere has no saved settings.
	if err := execute("stream", "vm.example", "--vm", "games", "-n", "other"); err == nil {
		t.Error("used the settings of another VM")
	}
}

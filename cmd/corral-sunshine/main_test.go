package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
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

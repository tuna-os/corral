package bootc

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSessionDiskProvisionScript_SaysThatASharedFolderWillNotOpen(t *testing.T) {
	if !strings.Contains(SessionDiskProvisionScript(), sharedFolderCheck) {
		t.Fatal("a desktop is built without the check")
	}
	bin := t.TempDir()
	run := func() string {
		t.Helper()
		cmd := exec.Command("/bin/sh", "-c", "set -eu\n"+sharedFolderCheck)
		cmd.Env = []string{"PATH=" + bin}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return string(out)
	}
	if out := run(); !strings.HasPrefix(out, buildNote) || !strings.Contains(out, "spice-webdavd") {
		t.Errorf("an image without spice-webdavd: %q", out)
	}
	if err := os.WriteFile(filepath.Join(bin, "spice-webdavd"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if out := run(); out != "" {
		t.Errorf("an image with spice-webdavd: %q", out)
	}
}

// A build that succeeds shows nothing of what the provisioning printed, except
// its notes.
func TestReportNotes(t *testing.T) {
	var got []string
	reportNotes([]byte("+ echo 'CORRAL_BUILD_NOTE traced'\nnoise\r\nCORRAL_BUILD_NOTE something is missing\r\n"),
		func(m string) { got = append(got, m) })
	if want := []string{"something is missing"}; !slices.Equal(got, want) {
		t.Errorf("notes = %q, want %q", got, want)
	}
}
